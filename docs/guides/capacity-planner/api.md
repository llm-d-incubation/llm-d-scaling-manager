A source's own policy wins, and anyone on the page can still set another target. In replay mode the replayed controller runs at them too, where the recording's policy sets no SLO ([the replayed controller](#the-replayed-controller)). Not given, the page starts at TTFT p90 1 s and TPOT mean 50 ms. |# Capacity planner: the HTTP API

The page the [capacity planner](README.md) serves draws what its HTTP API
returns. You can call the same API yourself: resolve a source once, then ask
for plans against it. Every figure is one the `capacity-planner` command line
also prints, from the same code.

This page lists every endpoint, flag, field and error. How the server is built
(its caches, the search, the page's scripts, the tests) is in the developer
page, [Capacity planner serve](../../developer-guide/capacity-planner-serve.md).

## Prerequisites

- [ ] `capacity-planner` from [Get the planner](README.md#get-the-planner).
- [ ] `curl`.
- [ ] A source: a directory of recordings ([record one](../record-for-capacity-planner/)),
  or a Prometheus you can reach ([what it must keep](metrics.md#what-your-prometheus-must-keep)).

## Ask for a plan

Start the server on a recordings directory. It listens on `127.0.0.1:8080`,
prints the address on stderr, and stops on Ctrl-C:

```bash
bin/capacity-planner serve --recordings ./recordings
```

Or on Prometheus, through a port-forward (both sources can be served at once):

```bash
bin/capacity-planner serve --prometheus http://localhost:9090 --namespace llm --kube-state-metrics
```

Resolve the inputs. A recording is named by its file name in `--recordings`,
never by a path:

```bash
curl -s localhost:8080/v1/inputs -H 'Content-Type: application/json' -d '{"model": "model-02",
  "source": {"kind": "recording", "name": "ols-sweep.jsonl.gz"}}'
```

With no `source`, the inputs are a Prometheus window of the last hour, ending
30 s ago on the capture step's grid, so that its last step's scrapes have
landed. The server answers that window again, as read, while it is read and
for a minute after (or the capture step, where longer); the next ask after
that reads only the cycles since. See [The live window](#the-live-window).
A window of your own:

```bash
curl -s localhost:8080/v1/inputs -H 'Content-Type: application/json' -d '{"model": "qwen3-32b",
  "source": {"kind": "prometheus", "namespace": "llm",
             "from": "2026-11-09T10:00:00Z", "to": "2026-11-09T11:00:00Z"}}'
```

`model` may be left out when the source holds one model. When a model has
more than one variant of a role, name the one to price with `prefillVariant`
and `decodeVariant` beside `model` (the CLI's `--prefill-variant` and
`--variant`). The error that asks for one lists the names.

`prefillVPPlateau: true` reads V_P from the occupancy plateau where the
prefill pods never queued (the CLI's `--prefill-vp-plateau`). It is
experimental and off by default: every figure priced from that V_P is
flagged `VPFromPlateau` and its `validation` reads OUTSIDE VALIDATED REGION,
the inputs' `assumed` says "prefill speed from the occupancy plateau
(experimental, --prefill-vp-plateau)", and the answer carries
`prefillVPPlateau: true`. A plateau that has not flattened is a lower bound,
flagged `VPLowerBound` as well. It gets its own `inputsId`, so plans,
reports, backtests and day plans on it never mix with the default's
([the page](page-and-commands.md#when-a-term-is-refused)).

`prefillHitAtCount: true` prices the prefix hit at each prefill count asked
for, not the one measured (the CLI's `--prefill-hit-at-count`; off by
default). At fewer prefill replicas than the source's the hit is the floor
hit x N'/N and each request computes more prompt tokens, flagged
`PrefixHitAtCount`; at more it is kept, flagged `PrefixHitHeld`. Where the
source holds vLLM's KV residency histograms, the hit at both fewer and more
replicas is the reuse-gap rule's, and the answer carries the fitted law as
`prefillHitModel`. The answer carries `prefillHitAtCount: true` and its own
`inputsId`.

`prefillVPServiceLine: true` reads V_P from the prefill service line
where the prefill pods never queued; a V_P read under a queue stands
(the CLI's `--prefill-vp-service-line`). It is off by default and not
validated: every figure's `validation` reads OUTSIDE VALIDATED REGION, and
the answer carries `prefillVPServiceLine: true` and its own `inputsId`.

`prefillFLoadCurve: true` prices f, the prefill imbalance, against the load
per pod at each prefill count whose fit is identified (the CLI's
`--prefill-f-load-curve`). It is off by default and validated on lab
recordings only: every figure's `validation` reads OUTSIDE VALIDATED REGION,
and the answer carries `prefillFLoadCurve: true` and its own `inputsId`.

`decodeLoopGain: true` adds `loopGain` to every decode TPOT figure (the
CLI's `--decode-loop-gain`): the loop gain at the figure's rate (`gain`), at
the knee (`kneeGain`), and the TPOT a 5% steeper ITL slope prices over the
figure (`move`, or `saturates`). A figure that slope moves 1.25x or more, or
saturates, is flagged `DecodeLoopGain` and reads OUTSIDE VALIDATED REGION. No
figure's value changes. It is off by default, and the answer carries
`decodeLoopGain: true` and its own `inputsId`.

Every forward decode figure carries `kappa`, with no flag: the decode knee,
the KV fill and the operating rate, and each TPOT at a rate. It is the
decode loop's condition number at the figure's rate, g/(1 - g) with g the
loop gain: a 1% error in the ITL line's slope moves the fill by about
`kappa`%, and the TPOT read there by as much or more. With no KV pull the
TPOT moves by `kappa`%; a KV pull (decode's time before the first token)
adds up to 1 point, since the TPOT moves by A k/(A k + B) x (1 + `kappa`).
With a batch term, the slope is the line's and the term's together. The knee's is the loop's at the knee's rate,
the most any rate under it reaches. A rate for a target (an inverse figure)
carries none: there a slope error moves the rate by at most its own size.
Nor does a TTFT, or a figure where the gain is not under 1. `kappa` moves no
figure. The CLI's text notes a `kappa` over 4 (a gain over 0.8), where the
figure rests mostly on the slope.

`experimentalTTFT: true` prices TTFT with the experimental TTFT model (the
CLI's `--experimental-ttft`): the seven TTFT switches that are off by
default, on for this source. It is for demonstration and not validated:
every prefill and TTFT figure is flagged `ExperimentalTTFT` and its
`validation` reads OUTSIDE VALIDATED REGION, the inputs' `assumed` lists
the switches, and the answer carries `experimentalTTFT: true`. It gets its
own `inputsId`, so plans, reports, backtests and day plans on it never mix
with the default's ([the page](page-and-commands.md#when-a-term-is-refused)).

The answer carries an `inputsId`. Price a scenario against it:

```bash
curl -s localhost:8080/v1/plan -H 'Content-Type: application/json' -d '{"inputsId": "sha256:...",
  "fleet": {"prefill": 1, "decode": 1},
  "traffic": {"classes": {"critical": {"rate": 6}}, "mix": {"promptTokens": 1000, "outputTokens": 1000}},
  "slo": {"ttft": {"statistic": "p95", "target": 0.5}, "tpot": {"statistic": "mean", "target": 0.004}},
  "assume": {"vp": 30000}}'
```

Everything but `inputsId` has a default: the recorded replica counts, the
observed mix, the policy's SLO and headroom, and as the rate the operating
point (headroom times the lower knee). A TTFT target has no default when
the policy sets none, as in the samples: send `slo.ttft`, or the plan is a
400. The answer's `limits.fleet` is the most the fleet serves under the
targets, here about 11 r/s, so 6 r/s holds.

## Endpoints

| Method and path | Does |
| --- | --- |
| `POST /v1/inputs` | Resolves a source for one model: a recording replayed to a cycle, or a Prometheus window captured in memory (seconds). Returns `inputsId` and every term with its source. |
| `POST /v1/plan` | Prices a scenario against an `inputsId`. |
| `POST /v1/size` | The fewest prefill and decode replicas whose fleet limit reaches a rate under the SLO, with the plan at that fleet; or why no fleet within the bound does. |
| `POST /v1/report` | One fleet judged at the load the source saw, for each request shape and load asked: utilization, knees, the SLO against load, a shape-by-load summary and a verdict per shape. The same report as `capacity-planner at-replicas -o json`. |
| `POST /v1/dayplan` | The prefill and decode replicas each bucket of the source's window needed, against the replicas it had: [the day plan](#the-day-plan). |
| `POST /v1/backtest` | The planner fitted on one window, predicting another step by step beside what the fleet measured: [the backtest](#the-backtest). |
| `POST /v1/predict` | A window predicted from its load alone, as a prediction file to keep: [predict and compare](#predict-and-compare). |
| `POST /v1/compare` | A prediction file scored against the same window measured: [predict and compare](#predict-and-compare). |
| `GET /v1/sources` | What the server reads: whether it reads a Prometheus, the namespaces it may read and the default one, and the file names in `--recordings` (sorted, at most 1000, `recordingsTruncated` true past that). A listed file that is not a learner recording is refused when loaded. Every user the API answers sees all of these. With `--allow-upload`, also the uploads (first, newest first), `uploads[]` with each one's `fileName`, `bytes` and `uploadedAt`, and `upload.maxBytes`. `replay` is true in replay mode (`--replay`) and absent otherwise: the page asks `GET /v1/replay` only then. |
| `POST /v1/recordings` | Uploads a recording, with `--allow-upload` only: [Upload a recording](#upload-a-recording). |
| `GET /v1/state/export?namespace=&model=` | The learned state of the live window, as a gzip file: [The learned state](#the-learned-state). |
| `POST /v1/state/import?model=` | Loads a learned state file (`Content-Type: application/gzip`), checked first: [The learned state](#the-learned-state). |
| `GET /v1/replay`, `POST /v1/replay` | With `--replay` only (a 404 without it): the replay cursor, and a move of it: [replay mode](#replay-mode). |
| `GET /v1/version` | The server's build, as `capacity-planner version` prints it: `build.release`, `build.commit` (the full commit), `build.buildTime` where the build stamped it (`-X main.buildTime=`), and `build.commitTime` where Go stamped the commit's time. It reads nothing and changes nothing. Every panel page (Live, What if, the day plan and the planner) shows it beside its title as `capacity-planner <release> · commit <short sha>`, with the full commit and the build time in the tooltip. |
| `GET /` | The page, with its files under `/page/`. |

Any other path is a 404.

## Flags

| Flag | What it does |
| --- | --- |
| `--recordings DIR` | Recordings a `recording` source names by file name. Serve refuses to start if it is not a directory. |
| `--prometheus URL` | The Prometheus a `prometheus` source reads. With it, every [capture flag](../record-for-capacity-planner/README.md#capture-flags) but `--from`, `--to` and `-o` applies: the role map, `--step`, `--policy`, the engine, TLS and the bearer token. The window comes with each request. |
| `--namespace NS` | The namespace a `prometheus` source reads when the request names none. |
| `--allowed-namespaces NS,...` | The namespaces a `prometheus` source may read. Default `--namespace` alone; with `--prometheus` one of the two is required. Another namespace is a 403; one that is not a DNS-1123 label a 400. |
| `--batch-cap N` | The engine's batch cap a window is captured with, as `capture --batch-cap`. |
| `--listen ADDR` | Where to serve. Default `127.0.0.1:8080`. Any address that is not loopback needs `--auth=kubernetes`, or for the unspecified address `--listen-all-in-container`; serve refuses to start without one. |
| `--listen-all-in-container` | Only for a container whose port is published to the host's loopback (`-p 127.0.0.1:8080:8080`). With `--auth=none` it allows `--listen` on `0.0.0.0:PORT`, `[::]:PORT` or `:PORT`, and nothing else. Refused in a Kubernetes Pod (`KUBERNETES_SERVICE_HOST` set). Serve prints a warning. The image's default command sets it. Never set it where the port is reachable from a network. |
| `--auth none\|kubernetes` | `none`, the default, is loopback only. `kubernetes` checks a bearer token: see [Kubernetes authentication](#kubernetes-authentication). |
| `--tls-cert-file`, `--tls-key-file` | The server's certificate and key. Required with `--auth=kubernetes`. |
| `--token-audiences A,...` | The audiences a TokenReview checks a token for. Default: the API server's own. |
| `--shutdown-timeout` | How long requests in flight may run after Ctrl-C. Default 10s. |
| `--plan-budget` | How long one plan may be priced. Default 5m; 0 is the default too. At most 9m. See [The plan budget](#the-plan-budget). |
| `--max-inputs N` | How many sources are loaded at once. Default 2. Each holds its replay's memory while it loads. Past it, `POST /v1/inputs` is a 503 with `Retry-After`. |
| `--inputs-cache-size SIZE` | The most memory the loaded sources kept may take in all, such as `256Mi` (the default). Each source's memory is an estimate, not a measure. At most 16 are kept. The least used is dropped first; the newest is always kept. The replays of the recordings read are kept beside them, so that the same recording is not read again, and take at most as much again. |
| `--cache-dir DIR` | Where the Prometheus windows read are kept, so that a restart reads only the cycles since the last one kept. Default `capacity-planner/windows` in your user cache directory (`~/.cache` on Linux, `~/Library/Caches` on macOS, `%LocalAppData%` on Windows). See [The live window](#the-live-window). |
| `--no-cache` | Keep no window on disk: a restart reads every window in full, and learns every window cold. |
| `--state-file FILE` | A learned state saved with `GET /v1/state/export`, loaded at start so the live window starts warm. Checked first: refused, with a line on stderr, when of another planner, Prometheus, model or fleet, or learned from more than 6 h ago. Needs `--prometheus`. See [The learned state](#the-learned-state). |
| `--allow-upload` | Lets people upload a recording from the page, or with `POST /v1/recordings`. Off by default. See [Upload a recording](#upload-a-recording). |
| `--upload-max-size SIZE` | With `--allow-upload`, the largest upload, such as `256Mi` (the default). |
| `--experimental-ttft[=v2\|=v2nl-line\|=v2agg]` | Alone, every source is read as if the request asked for `experimentalTTFT`. `=v2` instead prices every backtest that names no `ttftModel` with `rank-mixture`, and every source is loaded as if it asked for `ttftModel` `rank-mixture` (the main view's TTFT). `=v2nl-line` does the same with `rank-mixture-nl-line`, and `=v2agg` with `rank-mixture-agg`, the aggregated fleet's model ([how it reads](accuracy.md#the-aggregated-model---experimental-ttftv2agg)). Experimental, not validated. See [Serve with the experimental v2 models](page-and-commands.md#serve-with-the-experimental-v2-models). Not given, each source takes the TTFT model its class earns ([which model prices](accuracy.md#which-model-prices-by-the-fleets-class)); `=off` serves the classic model over that table. |
| `--rank-mixture-stratified=false` | With `--experimental-ttft=v2`, or a request naming `ttftModel` `rank-mixture`: price the model from each prefill rank's own random draws, the older way, where the request does not send `rankMixtureStratified`. On by default ([accuracy](accuracy.md)). |
| `--prefill-vp-plateau`, `--prefill-hit-at-count` | The planner's opt-in switches, by the names the other commands give them: every source is read as if its request asked for `prefillVPPlateau` or `prefillHitAtCount`. The inputs echo the switch and their `inputsId` names it, and every figure it moves carries its own flag and reads outside the validated region. A request may turn a switch on, never off. Off by default. |
| `--rank-mixture-kv-hold`, `--rank-mixture-remainder-spread` | With `--experimental-ttft=v2nl-line` only (a usage error without it): the variant's two modes, on for every backtest and source priced with the variant whose request does not set `rankMixtureKVHold` or `rankMixtureRemainderSpread`. Give them together ([accuracy](accuracy.md)). Each changes the `inputsId`. |
| `--rank-mixture-remainder-server` | With `--experimental-ttft=v2nl-line` and `--rank-mixture-remainder-spread` only (a usage error without them): the variant's remainder server, on for every backtest and source priced with the variant whose request sends `rankMixtureRemainderSpread` (or takes it from the server) and does not set `rankMixtureRemainderServer` ([accuracy](accuracy.md)). Changes the `inputsId`. |
| `--rank-mixture-min-fit-window D` | The shortest fit window the rank mixture (v2 or v2nl-line) prices from, wherever it prices: asked by `--experimental-ttft`, by a request, or chosen by the class table; needs no model flag. A request that names one overrides it (`rankMixtureMinFitWindow`). Default `12h`, under which the model abstains. Lower it (`2h`) to fit the model on a lab recording; every TTFT it prices from a window under 12 h is flagged `RankMixtureShortFitWindow`. Changes the `inputsId`. |
| `--tpot-dist-min-fit-steps N` | The fewest five-minute fit steps the TPOT distribution fits on, wherever it prices: asked by `--experimental-tpot`, by a request, or chosen by the class table; needs no model flag. A request that names one overrides it (`tpotDistMinFitSteps`). Default 24 (two hours), at least 4. Lower it (8) to fit the distribution on a lab recording; every percentile it prices from fewer than 24 steps is flagged `TPOTDistributionShortFit`. Changes the `inputsId`. |
| `--replay NAME` | Plays the recording NAME (a file name in `--recordings`) back as if it were live: [replay mode](#replay-mode). The server reads it at its snapshots once, when it starts. |
| `--replay-snapshots N` | With `--replay`: how many snapshots, evenly spaced by cycle, the last cycle the last of them. Default 48, at most 400. Each is a state held in memory, and the inputs kept grow past 16 to hold them all. |
| `--replay-window D` | With `--replay`: the window the Live graphs draw, ending at the cursor. Default `6h`. |
| `--replay-start D` | With `--replay`: where the cursor starts, past the first cycle. Default `--replay-window`. |
| `--replay-model M`, `--replay-decode-variant V`, `--replay-prefill-variant V` | With `--replay`: the fleet to play back where the recording holds more than one, as the request fields `model`, `decodeVariant` and `prefillVariant` name it; the model without its namespace. Default the only one; a recording of several without them fails, and `detail` names the flag to add. |
| `--ttft-target T[@STAT]`, `--tpot-target T[@STAT]` | The SLO a source whose scaling policy sets none starts from on the page and the panel, such as `8s@p90` and `50ms`: the inputs' `policy.ttft` and `policy.tpot` carry it with `from` `server`. The TTFT statistic is `p90` and the TPOT one the mean where none is named. A source's own policy wins, and anyone on the page can still set another target. Not given, the page starts at TTFT p90 1 s and TPOT mean 50 ms. |
| `--experimental-tpot=v2` | Every backtest that names no `tpotModel` is priced with `renewal-lognormal`, and every source is loaded as if it asked for `tpotModel` `renewal-lognormal` (the main view's TPOT p90 and p95). `=v2-mix` does the same with `renewal-lognormal-per-length`, the per-length mixture. Experimental, not validated. See [The v2 TPOT curve](page-and-commands.md#the-v2-tpot-curve). Not given, each source takes the TPOT model its class earns; `=off` serves the classic percentiles over that table. |

No request can name a host or a file path: the Prometheus URL is a flag, and a
recording is a file name inside `--recordings`, or the name the server gave an
upload. An error names no server path.

## Requests

Every request body is one JSON value of at most 1 MiB, sent as
`Content-Type: application/json`. An unknown field, or a second JSON value, is
a 400. An upload is the one exception: see below.

With `--auth=none` the server answers only requests addressed to a loopback
name (`localhost`, `127.0.0.0/8`, `[::1]`), so a web page that rebinds its own
name to 127.0.0.1 cannot read it. This holds with `--listen-all-in-container`
too. It is not access control: any client that reaches the port can send
`Host: localhost`. Only where you publish the port bounds who can ask.

## Upload a recording

Start the server with `--allow-upload`. On the page, pick the file under
**Upload a recording** and press **Upload**; the page then loads it. With curl:

```bash
curl -sS -X POST --data-binary @qwen3-32b.jsonl.gz \
  -H 'Content-Type: application/octet-stream' 'http://localhost:8080/v1/recordings?filename=qwen3-32b.jsonl.gz'
```

```json
{"schemaVersion": 1, "name": "upload:3f9a2b1c4d5e6f703f9a2b1c4d5e6f703f9a2b1c4d5e6f703f9a2b1c4d5e6f70.jsonl.gz", "bytes": 95114025,
 "fileName": "qwen3-32b.jsonl.gz", "uploadedAt": "2026-11-20T14:05:00Z"}
```

Load it as any recording, with `"source": {"kind": "recording", "name": "upload:3f9a2b1c4d5e6f703f9a2b1c4d5e6f703f9a2b1c4d5e6f703f9a2b1c4d5e6f70.jsonl.gz"}`.

- **Who can upload is who can open the planner.** Every user who can open it
  also sees every upload, as they see `--recordings`. With
  `--auth=kubernetes`, an upload needs `post` on `/whatif/v1/recordings`
  (below); `get` on `/whatif/*` does not allow it.
- **Kept as sent.** The planner does not rename anything in the file. To hide
  real names, upload an exported copy ([Real names in
  recordings](in-cluster.md#real-names-in-recordings)).
- **Where it goes.** A directory of the server's own, mode 0700, under
  `TMPDIR` (else `/tmp`). The name is `upload:` and the SHA-256 of the
  file's bytes. The optional `filename` is a label only: the page and
  `GET /v1/sources` show it beside the upload, its size and time, so
  people can tell uploads apart. Of its last path element, letters,
  digits, up to two accents after a letter, and ` ._-+()[],=@` are kept,
  anything else becomes `_`; trimmed, at most 80 characters. It names no
  file, and everyone who can open the planner sees it. It is not tied to
  who uploaded: the same bytes sent again, by anyone, under another name
  take that name; sent with none, they keep theirs. Either way they count
  as uploaded now, and newest. The last 4 uploads are kept; an
  older one is deleted, once no load is reading it. All are deleted
  when the server stops. A server that starts deletes what a stopped one left
  in the same `TMPDIR`, as after a container restart.
- **Send** `.jsonl` or `.jsonl.gz` bytes as `application/octet-stream` or
  `application/gzip`. Another type is a 415: a page on another site cannot
  send these types without asking the server first, and the server never
  answers that.
- **The same file twice** is a 200 with the name it already has, and counts
  as the newest upload again; a new one is a 201.
- **An upload may take 15 minutes** to arrive and be checked; other requests
  still have 30 s. An upload that sends nothing for 60 s is stopped with a
  408, so a stalled client does not hold the one upload slot.

The server reads every line before it keeps the file, and refuses:

| Status | When |
| --- | --- |
| 403 | The server was started without `--allow-upload`. |
| 413 | Larger than `--upload-max-size`; gunzips to more than 16 times it (4 GiB by default); or has a line longer than 64 MiB. |
| 400 | Not a learner recording: not JSON lines, a gzip cut short, no start line, or empty. |
| 408 | Nothing arrived for 60 s, or the upload took more than 15 minutes. |
| 503 | Another upload is being read. Ask again. |
| 500 | The server could not write the file to its disk. The response names no server path; the server's log has the detail. |

Loading an upload is refused with a 413 when the memory the loaded recording
would take, as estimated, is more than `--inputs-cache-size`, so one upload cannot push every
other loaded source out. A recording in `--recordings` is not refused this
way.

## The live window

A Prometheus window is read once, then kept:

- **A reload is a lookup.** The same request for the live window, while it
  is read and for a minute after its read (`source.read.freshSeconds`),
  answers the same inputs at once, without asking Prometheus.
- **A refresh reads the new cycles only.** Past that, the window moves on to
  the last hour ending now, and the server asks Prometheus only for the
  steps after the end it read last. The steps before it are the ones it
  read: a range query's sample at a step does not depend on where the range
  began, so the window is the one a full read gives. A window that does not
  overlap the one held, or another Prometheus or namespace, is read in full.
- **At most 4 range queries at once**, through the one HTTP client and its
  Grafana session, whose rotations are written back as before.
- **On disk, a restart is a refresh.** `serve` keeps each window read in
  one file per Prometheus (its host and path, which holds a Grafana data
  source's UID) and namespace, under `--cache-dir`, and prints the directory
  and the newest file's age on start. A file is pruned to the window last
  read. A file that does not read back whole is dropped, with a line on
  stderr, and the window read in full.

The files hold the cluster's metrics as your credential read them, and
nothing else: no cookie, no token, and of the URL only its scheme and host.
They and their directory are owner-only. To clear them, delete the
directory, or start with `--no-cache` to keep none.

### The learned state

The page shows the last hour, but the live window learns from a fixed
anchor: the start of the first window read. Each read feeds the analyzers
only the cycles since the last one, instead of replaying the whole span
again. The answer is the one a full replay from the anchor gives.

- **The anchor moves at 6 h.** While the window's end is within 6 h of the
  anchor, the anchor stays. Past that, it moves to the start of the window
  shown, and the state is learned again from there (cold). The window cache
  keeps the samples from the anchor on.
- **The self-check's folds stay with the anchor.** The folds are cut on the
  cycles learned when the anchor was set, and scored on that span only. Every
  read answers the same self-check until the anchor moves.
- **A restart starts warm.** Each learned state is kept beside its window,
  under `--cache-dir`, as `<window>-<key>.learned.gz`. A server starting on
  that directory replays it before it answers the window. It then asks
  Prometheus only for the cycles after the cached end.
- **Export and import.** `GET /v1/state/export` saves the state of the
  window read last (`namespace` and `model` pick another; `model` is the
  model the inputs name, such as `org/name`, URL-encoded). `POST
  /v1/state/import`, or `serve --state-file FILE`, loads one. Before it is
  used, a file is checked: it is refused when it was learned by another
  planner version, from another Prometheus, for another model or a namespace
  the server does not read, when its recording does not replay to the fleet
  and cycles it names, or when its anchor is more than 6 h back. A file
  refused is a 400 that says why, with a line on stderr, and the window is
  learned cold. With `--auth=kubernetes`, an import is `post` on
  `/whatif/v1/state/import`.
- **An import never silently goes back.** A file older than the state the
  window holds (its span ends earlier, or as late with fewer cycles) is a
  409 with `reason` `NewerStateHeld`, and the window keeps its own state.
  Its message says the file is older. Import again with `confirm=1` to
  replace it. A loaded import's
  answer carries `replaced` (`to`, `cycles`, `newer`) when the window held
  a state before.

`source.learned` says which state answered: `warm` (carried from an earlier
read, fed only the cycles since) or not (learned from the anchor in this
read), `from` (the anchor), `cycles`, `origin` (`memory`, `disk` or
`import`) and `foldsAt` (the cycle the folds were cut at).

**A state file holds the cluster's metrics.** It holds the recording the
analyzers learned from, generated from the window as your credential read
it: Pod names, replica counts, rates and latencies. It holds no cookie, no
token, and of the Prometheus URL only its scheme and host. Share it only
with people who may read that Prometheus. To drop the kept states, delete
the cache directory.

## The inputs

`POST /v1/inputs` returns:

| Key | What it is |
| --- | --- |
| `inputsId` | `sha256:` and a hash of the recording's bytes, the cycle, the model and the variants. The same source gives the same id. |
| `source` | The kind, the recording's name or the window, the cycle read and how many the recording holds. On a Prometheus window, `read`: `at` (when the read ended), `freshSeconds` (how long the server answers the window again as read), `cachedSeconds` (the span the server already held, 0 for a read in full) with `cacheAgeSeconds` (how long before `at` it was read) and `fromDisk` (it came from the window cache), `fetchedSeconds` (the span asked of Prometheus), and `rangeQueries` and `heldQueries` (the range queries asked of Prometheus, and those answered from what was held), `readSeconds` (how long this request spent reading the window, measured: the queries, and the capture and recording made from them over the span learned from, which is most of it when nothing is fetched) and `reused` (the window's recording was made before, by a read with the same options, and nothing was captured or made again). The `Server-Timing` header splits the read into `fetch`, `capture`, `generate` and `save`. On the live window, `learned`: the learned state the inputs were read from ([The learned state](#the-learned-state)). |
| `fleet` | The prefill and the decode variant, with their replica counts at the cycle, `gpusPerReplica` where the source states it, and `startSeconds`, how long a new replica of the role took to become Ready as the source's start learner measured it (its slowest measured variant of the role; `startSeeded` true where it is a ScaledObject's seed, nothing measured), absent where none was learned; and `startLead`, the other terms of the role's day-plan lead: `detectionSeconds` (the controller's interval), `startP90Seconds` (the largest, over the role's variants, of the 90th percentile of each variant's last 13 admitted starts; with one or two starts it is about the slowest; absent with none) and `warmUpSeconds` (how long a new replica waits Ready before its readings count). |
| `observed` | The mean prompt and output, the prompt's spread and `prefixHitRate`, the prefix-cache hit the fleet is priced at (0 where the engines cache no prefix); the default buckets (1k, 4k, 8k, 32k, 128k, each named by its upper edge) and the one the mean prompt falls in. The request rate and the share per bucket are refused (`NoPerRequestLengths`): the source carries neither. |
| `policy` | The policy's TTFT and TPOT objectives (each with `from` `server` where the policy sets none and the server was started with `--ttft-target` or `--tpot-target`), the headroom (`scaleUpThreshold`), the flow-control state, and `router`: what the router scores, read from its own series (see [Router policy](page-and-commands.md#router-policy)), absent where the source holds none of them. `router.policy` is `cache-aware and load-aware`, `cache-aware`, `load-aware`, `neither`, one side with the other `not detected`, or `not detected`; `cacheAware`, `loadAware`, `loadAwareByHit` and `loadAwareBySpread` are each `yes`, `no` or `not detected`, with the reason and the evidence (kept share at light and heavy load, spread counts). It sets no price. |
| `terms` | V_P, a, f, the prompt and its cv, the KV transfer, the router hop, the ITL line, the KV capacity and per-request KV, the batch cap, the context window (`maxModelLen`), and R_q at p90: each with its source, or the refusal that stopped it. |
| `assumed` | Every input the source did not give, in the CLI's words. |
| `measured` | Where the source has router histograms: its busiest UTC hour (`from`, `to`, its mean `rate` and its `requests`) and the TTFT and TPOT the router measured over it, `ttft` and `tpot` at the `statistic` `mean`, `p90` and `p95`. Each gives its `value` in seconds, or the `bucket` (`lo`, `hi`) that holds it where the bucket is too wide to place it, or `why` it is not given (above the top bucket, too few requests, not measured). It prices nothing: the answer panel shows it as what users saw. Absent with no histograms or under 10 cycles in the hour. |
| `ttftModel` | With the request's `ttftModel` `rank-mixture` or `rank-mixture-nl-line` (or `serve --experimental-ttft=v2` or `=v2nl-line`): the experimental TTFT model fitted on the source, as a backtest fits it, which the plan, the size and the report then price TTFT with. `model` names which one, and `label` says so too (`Experimental TTFT model` for v2, `Experimental TTFT model v2nl-line` for the variant). The inputs request also takes `rankMixtureKVHold`, `rankMixtureRemainderSpread`, `rankMixtureRemainderServer` and `rankMixtureMinFitWindow`, as [the backtest](#the-backtest) does, each the server's default where absent; each changes the `inputsId`, and the fit reports `shortFitWindow` where the window was under 12 h. It also carries `abstained` (why it prices nothing; the planner's TTFT then stands), `heldOut` (on the source's held-out self-check folds, at the `statistic` `mean`: `within` 20% and read `low` of `steps`, the `medianRatio`, the rates `rateFrom` to `rateTo` and the recorded `prefill` and `decode` fleet), `evidence` (that in words), `measuredUpTo` (the highest step rate served, r/s) and `fit`. The inputs request's `ttftModel` names the model; it changes the `inputsId`. Its `rankMixtureStratified` false prices the model from each rank's own draws, as in [the backtest](#the-backtest), and changes the `inputsId` too. The plan's `ttft.model` says whether it priced that fleet (`priced`, else `notPriced`), and each figure past `measuredUpTo` carries `extrapolated` true. The report carries the same `ttftModel`. |
| `tpotModel` | With the request's `tpotModel` `renewal-lognormal` (or `serve --experimental-tpot=v2`): the experimental TPOT distribution fitted on the source, which the plan, the size and the report then price TPOT p90 and p95 with, around the planner's own mean. `label`, `abstained` (why it prices nothing; the planner's percentile then stands), `heldOut` (on the source's self-check folds, at the measured mean: of `steps`, `p90Inside` and `p95Inside` put the predicted percentile in the measured one's joint bracket ([how it reads](accuracy.md#where-a-measured-tpot-p90-or-p95-lies-the-joint-bracket)); the recorded `decode` count), `evidence` (that in words), `measuredUpTo` (the highest step rate served, r/s), `p90Ratio` and `p95Ratio` (the percentile over the mean at every rate) and `fit` (as a backtest's `tpotDistribution`). The inputs request's `tpotModel` names the model; it changes the `inputsId`, and the source's `selfCheck` prices its TPOT p90 with it (the percentile it scores). The plan's `tpot.model` says whether it priced that fleet (`priced`, else `notPriced`: a statistic other than p90 or p95, a stated output length or `assume.tpotRatio`), `tpot.ratio` names the `source` "experimental TPOT model", and each TPOT figure past `measuredUpTo`, per decode replica, carries `extrapolated` true, a size's steps among them. The report carries the same `tpotModel`. |
| `models` | Which TTFT model and TPOT percentile model the main view prices with, and why, each as `{model, class, asked, provisional, noModes, fallback, aggLine, reason}`: a model the request (or the server's flag) asked for (`asked`), else the one the fleet's `class` earns in the planner's class table, else the classic one (`model` empty). The table holds three provisional entries, each with `provisional` true and a `reason` that says what it rests on: a P/D fleet fitted on 12 h or more takes `rank-mixture` (v2 as shipped) and `renewal-lognormal`; a P/D fleet on a shorter window takes `rank-mixture-nl-line` without its modes (`noModes` true) and the classic TPOT model; an aggregated fleet takes `renewal-lognormal` around the mean of the aggregated TPOT line (`aggLine` `select`), in a backtest only: the main view and the day plan read the table without that entry. None names a `fallback`: where v2 abstains on the fit, `reason` reads "classic: v2 abstained (why)" and the classic figure and its band price. An entry that names a `fallback` cites that model's own verdict on the class; where its model abstains, the fallback is fitted without its modes in its place: `model` names it and `reason` reads "v2nl-line without modes, after v2 abstained (why); ...", and the fitted model's `fellFrom` and `fellWhy` say the same; where it abstains too, `reason` reads "classic: v2 abstained (why); v2nl-line without modes abstained (why)" and the classic figure and its band price; an answer where neither latency chose a model (every other class, or both `off`) carries no `models` block, byte for byte the answer before the table; where one latency chose a model, the other reads "classic: no TTFT model validated for this class" or "classic: no TPOT model validated for this class" ([which model prices](accuracy.md#which-model-prices-by-the-fleets-class)). A model the class earns is fitted as if asked, the TTFT variant with both its modes unless `noModes`. A request's `ttftModel` or `tpotModel` `off` asks for the classic model over the table. Where the model chosen abstains, `model` is empty and `reason` says "classic: ... abstained (why)": the classic model priced. The report, the backtest and the day plan carry the same `models`, each as it priced: a day plan that does not ask for `experimentalModels` names the classic models. |
| `cachedTokenCost` | With the replay switch `slo-ttft-cached-token-cost` on (off by default): `phi`, what a cached prompt token costs a request over a computed one, fitted on the source's own steps; `fitted`, the `steps` it was fitted on, the `cachedShare` (the share of the whole prompt the engines did not compute), phi on the `firstHalf` and the `secondHalf` of the steps, and `why` where it was not fitted (phi is then 0 and nothing moves). Absent with the switch off. |

**The context window**, `maxModelLen`, is the smallest `--max-model-len`
(SGLang's `--context-length`) that the prefill and decode variants' recorded
arguments set. It is refused `NotRecorded` when none is set, and
`UnreadableArgument` when either variant sets one the planner cannot read.
`--max-model-len` is read as vLLM reads it: a lower-case suffix is decimal
(`16k` is 16000), an upper-case one binary (`16K` is 16384), and `auto` or `-1`
is the model's own, which the source does not carry.

## The scenario

`POST /v1/plan` takes:

| Key | Default | Notes |
| --- | --- | --- |
| `inputsId` | required | From `POST /v1/inputs`. |
| `fleet.prefill`, `fleet.decode` | the recorded counts | 1 to 64. |
| `traffic.classes.critical.rate` | the operating point | Requests per second over the model: in v1 the total rate. `regular` and `batch` must be 0. With one knee refused, the default is headroom times the other knee, a rate to start from (see `limits.chosen.rateSource`); where the fleet limit is lower, that limit. Required (a 400 without it) only when neither knee is answered at a known safe edge and decode served no rate to hold its knee at. |
| `traffic.classes.critical.concurrency` | none | The load as requests in the system on average, in place of `rate` (giving both is a 400). The plan prices at the rate at which the scenario's fleet holds that many: rate x (TTFT mean + (OL - 1) x TPOT mean) equals it (Little's law), found below the lower knee. `limits.chosen.rateSource` is then `concurrency`, and `limits.chosen.fromConcurrency` gives the concurrency asked and the rate, with `atKnee: true` where the fleet holds fewer requests than that below its knee: the rate is then the knee's (or where the mean time in system is first refused, short of it), and more concurrency adds queueing, not throughput; `lowerBound` is never set (a TTFT priced from a lower bound of V_P is not an upper bound, #515). A 400 where no knee is answered, where the fleet holds fewer than that below a prefill knee that is only a lower bound (whether it saturates there is not known), where the mean TTFT or TPOT is refused at every rate, or with no output length known. Above 0 and at most 1048576. |
| `traffic.mix` | `"observed"` | Or `{"promptTokens": N, "outputTokens": N, "prefixHitRate": h}`, priced as the CLI's `--assume-input-tokens` and `--assume-output-tokens` and flagged `AssumedShape`. `prefixHitRate` is a prefix-cache hit from 0 to below 1, priced in place of `observed.prefixHitRate` as a report's `IL/OL/hit` shape is; a plan and a size take it, a day plan refuses it (each bucket's prompt is priced as its own cycles read it). The hit nets the prompt priced, so state `promptTokens` beside it: on a P/D fleet the observed prompt is what the prefill pods computed, already net of their cache, and a hit alone moves no prefill figure. Any key left out stays observed. Or `{"bucket": T, "step": S}`, a day plan's bucket starting at `T` (RFC 3339) at the day plan's step `S`: priced as the day plan priced it, at the bucket's own shape and held to what it measured (its TTFT anchor, decode's TPOT scale and R_q, the rate decode served). Beside `bucket`, `promptTokens`, `outputTokens` and `prefixHitRate` are moves off the bucket's own `shape`: a length scales the length the bucket is priced at by its ratio to the one `shape` shows, and a hit scales the prompt the bucket's prefill pods compute by the ratio of misses, (1 - h) / (1 - `shape.prefixHitRate`); the bucket's own values price the bucket exactly. A hit below the bucket's drops the rate decode served. A bucket with no read prompt or no hit in its `shape` prices them as stated. |
| `traffic.arrivalCV2` | Poisson | As `--arrival-cv2`. |
| `slo.ttft` | the policy's | `statistic` `mean` or `pNN`, `target` in seconds. A TTFT target is required. `bucketTargets` sets a target per bucket of the per-bucket view, keyed by bucket name. |
| `slo.tpot` | the policy's (a mean) | `statistic` `mean`, `pNN` or `none`. |
| `headroom` | the policy's `scaleUpThreshold` | (0, 1]. |
| `assume` | none | `vp`, `a` (seconds), `promptCV`, `tpotRatio`, `routerHop` (seconds), `itlB` (seconds), as the CLI's `--assume-*` flags; or `itlBFromFloor: true`, the CLI's `--assume-itl-b floor`. Each is flagged. `itlB` and `itlBFromFloor` act only on a `pinned-B` line refused `PinnedDefaultB` (not a `held` or `borrowed` one); the inputs' `itlBFloor` term is the B the floor gives. `flowControl` (`on` or `off`) states the router's flow control, the CLI's `--flow-control`, and is flagged as stated. `routerWait` is how a TTFT past the prefill flow-control onset carries the router's wait: `inPrefill` (`--router-wait-in-prefill`, router v1.0.0), `gateStage` (`--price-router-wait`, router v0.11.0) or `none` (flagged `AboveFlowControlOnset`; use it on router v0.11.0); absent, the CLI's default, `inPrefill`. `gateStage` puts every figure outside the validated region, as its flag does; with `inPrefill` a figure the switch prices is outside through its `FlowControlWaitPriced` flag. API only: the page does not set `flowControl` or `routerWait`. `loadAwareRouter: true` states that the router balances prefill by load (llm-d's EPP queue scorer), the CLI's `--load-aware-router`: f is held up to the utilization it was learned at, then falls to 1 at the pooled prefill knee, which lifts that knee. It is stated, never read from the router's series (`policy.router` reports those, and sets no price), and every figure reads outside the validated region with it; absent or `false` (the default), f is held at every load. The page sets it with **My router balances prefill by load** under **Assume a term**. |
| `views.allTrafficPerBucket` | off | The per-bucket view: one line per bucket, "if all traffic were bucket b". |
| `bucketEdges` | 1024, 4096, 8192, 32768, 131072 | The per-bucket view's upper edges, in tokens. Needs `views.allTrafficPerBucket`. |

### Bucket edges

- 1 to 8 edges, ascending, each a whole number from 1 to 1048576. Anything
  else is a 400 naming the edge.
- Each bucket is named by its edge: in k when it is a whole number of 1024
  tokens (`16384` is `16k`), else in tokens (`2000` is `2000`).
  `slo.ttft.bucketTargets` keys are these names; a key that names no bucket of
  the plan is a 400 listing the plan's buckets.
- Edges move only the per-bucket lines, each priced with every request at its
  edge. The limits read the mix line and do not move.
- Asking for the default edges is the same plan as asking for none.
- Each edge not priced before costs a fleet's curves: eight fresh edges took
  about 13 s on a cold server.
- When the context window is known, a line whose edge plus the output tokens
  passes it is flagged `EdgeBeyondContext`: vLLM refuses such a request. The
  line is still priced. With the window unknown nothing is flagged.

## The plan

`POST /v1/plan` returns:

| Key | What it is |
| --- | --- |
| `scenarioId` | A hash of the scenario with its defaults applied. The same scenario gives the same id and the same bytes. |
| `banner` | What every TTFT figure says of itself: it is not validated. |
| `scenario` | The request with its defaults applied. |
| `ttft.line` | The mix line: its curve (65 rates, crowded toward the lower knee), its floor, point A (`atRate`, the TTFT at the chosen rate) and point B (`atTarget`, the rate at the target). |
| `ttft.perBucket` | With the per-bucket view, one line per bucket, each with its own knees, target and points. No limit reads it. |
| `ttft.markers` | The prefill and decode knees, the operating-point cap (headroom times the lower knee, decode's at the edge the fleet limit holds it at: its band's safe edge, or, where that edge is not known, the rate decode served over the always-answer factor squared, flagged `AnsweredRefusal`; with one knee refused and nothing served to hold decode's at, that knee's refusal, decode's first; a source with no prefill variant at all keeps a cap from the decode knee alone), and the flow-control onsets when flow control is on. A decode knee read at no positive rate is written as the refusal it stands for, never as 0. |
| `tpot` | The TPOT line at the statistic asked (`pNN` is the mean times R_q, with R_q's source in `ratio`), its curve, floor and points. Absent with `"statistic": "none"`, or when neither the request nor the policy sets a TPOT target. |
| `limits` | `prefill`, `decode`, and `fleet` (the operating-point cap applied, with `withoutHeadroom`, `capApplied` and `binding`, the role with the lower limit; a fleet limit always answer gives at 0 r/s, nothing known, is written as the refusal it stands in for, as are the headroom under it and the `marginal` limits, never as 0); and `chosen`, the chosen rate, its headroom under the fleet limit, and `rateSource`: `request`, `concurrency`, `operating point`, or with one knee refused `prefill knee; decode not priced` (also where decode's knee has no known safe edge and decode served no rate to hold it at) or `decode knee; prefill not priced` (also where the prefill knee is answered at no finite positive rate), or `decode knee held as refused` where decode's knee has no known safe edge and its hold at the rate decode served sets the cap, or `fleet limit` where the fleet's own limit (its TTFT end to end, or decode's TPOT) is under the cap: a plan given no rate never starts over its fleet limit. `chosen.concurrency` is the load at the chosen rate as requests in the system on average (Little's law): `fleet`, the rate x (TTFT mean + (OL - 1) x TPOT mean); `prefill`, the rate x a request's mean time in the prefill engine (its wait on the prefill pod, a cached prefix's load from a tier, and the prompt's own compute; not the fixed latency, the KV transfer or the router's gate, which no engine holds); `routerQueue`, the rate x the wait at the router's flow-control gate, where that gate is priced as a stage (`assume.routerWait` `gateStage`); `decode`, the rate x OL x TPOT mean, the sequences decoding at once, and `decodePerReplica`, the same over the decode replicas (a group of several Pods is one; `decodePerPod` is the same figure under its old name, deprecated). `fleet` is more than the roles' sum: it holds the fixed latency, the hop, the KV pull and decode's first token too. The roles are what the engines' `vllm:num_requests_running` + `num_requests_waiting` count on average, but vLLM sets those gauges after each step has dropped the requests it finished, so a prompt prefilled in one step never shows in them: on prefill pods they read under `prefill`. The pods' own histograms read it: the request rate x the mean queue plus prefill time. Each is refused where the mean it rests on is. At or past the lower knee, or where the mean TTFT or TPOT is refused `Saturated` short of it (a queue such as the KV pull's saturating first), `unbounded` is true and `fleet` is refused `Saturated`: the queue grows there, and no average holds. With no TPOT asked, `decode` is absent, unless the decode knee is refused: then `decode` and `fleet` are that refusal. |
| `marginal` | The fleet limit with one more prefill replica, and with one more decode replica: the limit, the change, and which role binds. |
| `flags` | Every flag in the plan once, with the places it qualifies. |
| `assumed` | Every assumed input, in the CLI's words. |

Every figure is an object holding `value` or `refused`, never both. A refused
figure has no number, and no refusal is written as 0. A figure's `band` is its
bootstrap band over the ITL line's readings, with `blocks`, the distinct blocks
of cycles it was drawn from. Every band is widened about its figure for its
blocks (3.4x at 2, 1.34x at 5, 1.14x at 10); the text names the blocks under 5,
where the edges mean little. The widened edges are not held to a physical cap,
so a fill's `hi` can pass 1. A window with no more than one block of cycles
(a decode fleet with more pods than the ITL window holds readings) has
nothing to resample, and its figures have no bootstrap band. A TPOT's band is
then calibrated on held-out recordings: each edge is widened by e^q, where q is
the quantile of held-out error for the decode engine's MoE class (`M=moe-ep`,
`M=unknown`), at nominal coverage 0.8. A TPOT with no bootstrap band is banded about its value.
`band.calibration` names the row it rests on: `cell` (absent where pooled over
every class), `statistic`, `logQuantile`, `coverage` (nominal), `heldOutCoverage`
(what the class reached on held-out recordings), `clusters` (recordings),
`figures`, `calibration`: `class`, `pooled` or `untested`, and `wide` where the
row rests on fewer than 5 recording clusters. Its `sensitivity` is the span over
V_P and f, ±15%, with `hiRefused` or `loRefused` where a corner is refused.
The knees, both points, the TPOT's points and the limits carry `validation`:
whether a measured run covered the figure, and how far off it read there
([how accurate each figure is](accuracy.md)): inside a measured row it also
gives the kind of range (`spread`), the independent load levels (`levels`)
and `holdout`, false for an in-sample row. Curve points carry none.
The full key list is pinned in
[`internal/whatifapi/testdata/schema-v1.txt`](../../../internal/whatifapi/testdata/schema-v1.txt).

### Latency estimates

The TTFT and TPOT at a plan's rate, every TTFT and TPOT of a backtest step,
and every TTFT and TPOT of a report's tables (each row's and its `cell`'s)
carry an `estimate`. It says what the latency is likely to be even where the
model refused the figure. The figure itself does not change: a refused figure
stays refused, and nothing the planner sizes, scores or judges reads the
estimate. The server's `serve` turns estimates on; a backtest or a report
request can turn them off with `"estimates": false`.

A TTFT at 0.85 or more of the fleet knee (a plan's rate, a backtest step's
`kneeShare`, a report row's `shareOfKnee`) is `model-near-knee`. No shipped band is
calibrated for it (its 2 recording clusters left no held-out fold), so it is a
bound from below: `bound` is `atLeast`, `value` is the figure's no-queue floor,
there is no `band`, and `reason` starts "near an uncertain knee". Show it as
"≥ value", never as a point or with a "±".

| Key | What it is |
| --- | --- |
| `value`, `unit` | The estimate: in seconds for a latency, in r/s for a limit or the headroom (see [Limit estimates](#limit-estimates)). Absent for `none`. For a bound it is the bound, not a point. |
| `source` | Where the value came from, strongest first: `model` (the figure's own value), `model-near-knee` (a TTFT the planner's own model priced at 0.85 or more of its knee, where its queue term is not reliable), `trend` (a line of the source's own measured latency against load per pod, read inside the load it measured), `bound` (that line at the edge of the measured load, past it), ``ttft-fallback` (a TTFT the TTFT model refused, priced with V_P and a from the prefill engines' own request timing, flag `TTFTFallback`; `modelRefused` names the refusal, the band is 1.57x either way, its upper side widened past the most any Pod served, and the figure is provisional), `decode-fallback-line` (a decode figure priced on the decode fallback line, flag `DecodeFallbackLine`: no full ITL line fitted, so the line runs through the floor read below the band with the readings' slope; its band is calibrated on recordings where the full line is known, and the figure is provisional), `decode-class-prior` (a decode figure priced on the model class's prior, flag `DecodeClassPrior`: the variant's readings give no line of its own that prices (too few of them, or none the fallback line fits), so the line runs through them at the slope its class holds; banded by the prior's calibration, provisional), `none` (nothing could read one). |
| `bound` | Set only for a bound: `atLeast` (from below: the load is above any measured, or the figure is near the knee) or `atMost` (from above: the load is below any measured). Test `bound`, not `source`, to tell a bound from a point: a `model-near-knee` estimate with no band of its own is a bound from below whose `value` is the figure's no-queue floor (`floor`), not its `value`. |
| `reason` | Why each stronger source refused, what the value rests on, and what its band does not rest on. |
| `modelRefused` | The model's refusal reason, where it refused. |
| `band` | Where one is known: see below. |

The band is calibrated to hold `coverage` (0.80) of held-out measured
figures. It is a factor `factor` around the value:

- A point (no `bound`): from `lo` = value / factor to `hi` = value × factor.
  `spread` is factor - 1, the share printed as "±".
- `atLeast`: from `lo` up, with no `hi`. It reaches below the bound only.
- `atMost`: from 0 (`lo`) up to `hi`. It reaches above the bound only.

`spread` is present for a point only: a bound's band is one-sided, so a "±"
would misstate it. `wide` is true when `factor` is over 3, or when the band's
row rests on fewer than 5 recording clusters of its class. Such a band is too
wide or too thinly calibrated to plan on, and the page says so instead of
printing the number.

The bands are calibrated per model class, the decode engine's MoE class (the
class table's `M`: `moe-ep`, `moe-tp`, `dense`, or `unknown` where the engine's
configuration was not read), on held-out error: each recording cluster left out
in turn, the quantile of the others' log error at 0.80. On the development
recordings the held-out coverage was 0.76 to 0.80 for the `model` TTFT and TPOT
bands of both classes read, and 0.79 to 0.80 for the TPOT ITL band. The bias is
not taken out: a band is centred on its figure.

`calibration` says what the band was calibrated on:

| Value | Meaning |
| --- | --- |
| `class` | Held-out figures of the figure's own statistic and model class. |
| `pooled` | A wider pool: every class, or every statistic of the figure's class, where no row of its own statistic and class was calibrated. |
| `untested` | A row no held-out fold scored. No shipped band is untested today. |
| `own-fit` | The trend's own steps, each left out in turn: no calibration covers it, and it may hold less than it says. |
| `span` | A limit the model priced, on a fleet limit's estimate: its span over V_P and f (`sensitivity`). It is never tested on held-out figures. |

`clusters` is the number of recording clusters the band was calibrated on.
Coverage 0.80 means about 1 in 5 measured figures falls outside the band.

#### Limit estimates

A plan's limits the model refused (`limits.prefill`, `limits.decode`,
`limits.fleet`) carry an `estimate` too, in r/s, so that the maximum rate and
the headroom read off it still have a figure. A priced limit carries none,
and so does `limits.fleet.withoutHeadroom`.

- A role's limit is the rate at which the source's own trend of that role's
  latency reads the SLO's target, at the SLO's statistic: the TTFT trend for
  `limits.prefill`, the TPOT trend for `limits.decode`, times the pods the
  load is per pod of. Inside the measured load it is a point (`trend`).
  `bound` reads on the rate: `atLeast` where the trend still meets the target
  at the highest load measured (the limit is that rate or more), `atMost`
  where it misses the target at the lowest (that rate or less).
- The band is the trend's latency band (its point row: the latency is read
  inside the measured load), carried through the line to the rate: the rates
  at which the line reads the target divided and multiplied by the latency
  band's factor. A point takes the wider side. A bound takes only the side it
  reaches, the low side for `atLeast` and the high side for `atMost`, so a
  target the edge clears by more than the band is a bound with factor 1,
  never a wider band the looser the target. Where a side reaches no rate (the
  line does not rise), the factor is held at 1000, `wide`. The band is
  calibrated on latencies and is not itself tested on rates; `calibration`
  names the latency band's.
- The fleet's limit is the lower of the roles': a priced role's own value,
  its band its span (`span`), or a refused role's estimate. Its `bound`
  follows the roles': `atMost` where another role is known only as at most
  its value, `atLeast` where the lower role is known only as at least its
  value (an estimate bound from below, or a prefill limit priced from a lower
  bound of V_P, flag `VPLowerBound` or `KneeAtServedWork`), and a point with a
  band spanning both where it is neither. The band reaches down to the other
  role's where that one reads lower. There is no operating-point cap: a
  refused knee leaves none. `reason` names the role that binds, and never
  says a role known only as at least its value binds.
- A plan at a stated prefix hit (`traffic.mix.prefixHitRate`) outside the
  hits the source's TTFT trend was read at reads no TTFT trend: the TTFT at
  the rate and `limits.prefill` the model refused carry an estimate with no
  value, `source` `none`, and a `reason` that starts `hit outside the
  measured range:` and names the stated hit and the range. `limits.fleet`
  then has no value either, rather than the decode limit's, and the headroom
  no estimate. The trend was measured at the source's own hits, and read at
  a lower one it priced a TTFT under target where the prefill limit was a
  small share of the rate.
- `limits.chosen.headroom` the model refused carries the fleet's estimate
  less the chosen rate, on the same side, its band's ends moved by the rate
  and with no `spread`: a headroom can be 0 or below, so no share of it is a
  band.

## The size

`POST /v1/size` takes the plan's keys except `fleet`, `views` and
`bucketEdges` (asking for edges is a 400), and two more:

| Key | Default | Notes |
| --- | --- | --- |
| `traffic.classes.critical.rate` | required | The rate to size for. A `concurrency` is a 400: it is a rate only on a given fleet, and here the fleet is the answer. Translate it with `POST /v1/plan` on a fleet, and size for that rate. The answer's `plan` carries `limits.chosen.concurrency` at the rate, on the fleet found. |
| `maxReplicas` | `{"prefill": 32, "decode": 32}` | The most replicas of a role it tries, 1 to 64 each. |
| `sizeOn` | `point` | What the fleet must reach the rate with: `point`, its limit, or `low`, the low end of the limit's span over V_P and f (about five times the cost). |
| `spare` | `0` | Replicas of each role to add to the answer, 0 to 64: `answer.withSpare` is the fleet that still serves the rate with that many replicas of each role lost. |

On a source with no prefill variant the size counts pods instead: see
[a fleet with no prefill role](#a-fleet-with-no-prefill-role). The search
finds the fleet of the fewest GPUs whose fleet limit reaches the rate: each
role's replicas times its GPUs per replica, as the inputs state them
(`fleet.prefill.gpusPerReplica`, `fleet.decode.gpusPerReplica`). Of two with
as few GPUs, the one with fewer replicas in all, then the one with fewer
decode replicas. With both roles at the same GPUs a replica, that is the
fewest replicas, as before v0.12.3; where the inputs do not state both, it
counts replicas (`minimizes: "replicas"`). The report's `needed` fleet is
found the same way, and a fleet with fewer replicas of a role than the one
judged must also hold that role at the peak.

| Key | What it is |
| --- | --- |
| `sizeId` | A hash of the scenario, the bound, `sizeOn` and a `spare` above 0. The same size gives the same id and bytes. |
| `rate`, `maxReplicas`, `sizeOn`, `spare` | What was asked; `spare` absent at 0. |
| `minimizes` | What the search minimised: `gpus`, or `replicas` where the inputs do not state both roles' GPUs per replica. |
| `searched` | How many fleets the search priced, besides the answer's plan. |
| `answer.fleet` | The fleet of the fewest GPUs (or replicas). |
| `answer.gpusPerReplica`, `answer.gpus` | Each role's GPUs per replica and the fleet's GPUs; absent where the inputs do not state both roles'. `answer.withSpare.gpus` is absent likewise. |
| `answer.withSpare` | With `spare` above 0: `spare`, `fleet` (the answer plus `spare` replicas of each role) and its `gpus`. It serves the rate with `spare` replicas of each role lost at once, since the answer does. Map it onto `minReplicaCount`, `maxReplicaCount` and quota as [the guide](page-and-commands.md#size-for-failures-minreplicacount-and-quota) says. |
| `answer.limit`, `answer.binding` | The plan's `limits.fleet` at that fleet, with its span in `sensitivity`, and the role that binds; `limit.boundBy` says which SLO or cap sets it. Sized on `point`, the span's low end may be under the rate. |
| `answer.headroom` | The limit less the rate; sized `low`, the span's low end less the rate. |
| `answer.fewerPrefill`, `answer.fewerDecode` | The fleet with one replica fewer of that role: its limit, its shortfall (`headroom`, negative), and the role that binds. Absent when the role has one replica. |
| `answer.plan` | The plan at that fleet, exactly as `POST /v1/plan` returns it. |
| `unmet` | Instead of `answer` when no fleet within the bound serves the rate: `refused` (the reason, such as `NoPrefillCapacity` or `TargetBelowFloor`, or `ReplicaBoundReached` with the figure the bound reached), `role` (`decode`, `prefill`, or `fleet` when each role alone reaches the rate and the fleet does not), and `atBound`, the fleet at the bound. |
| `aggregated` | On a source with no prefill variant only: how the pods were priced, as a day plan's `aggregated`, with `ttftAt` and `tpotAt` (the latency at the answer's pods, or the bound's, and the rate), `refused`, `flags` and `notes`. `answer.fleet.prefill` is 0, `answer.plan` is absent, and `fewerDecode` is one pod fewer. |

A size with no fleet within the bound is a 200 with `unmet`, not an error.
A decode knee the source refuses (such as `NoLine`, `PinnedDefaultB` or
`NoCapacity`) is `unmet` for
`decode` even with no TPOT asked: nothing else bounds decode, so the fleet
limit is that refusal, as in the plan's `limits`.
[What to do about each reason](troubleshooting.md#refused-figures).

## The report

`POST /v1/report` judges one fleet: is it under-provisioned, right-sized or
over-provisioned at the load the source saw (its p95 less counting noise by default)? Resolve
the source first, then:

```bash
curl -s localhost:8080/v1/report -H 'Content-Type: application/json' -d '{"inputsId": "sha256:...",
  "fleet": {"prefill": 2, "decode": 3},
  "shapes": ["measured", "1k/1k", "16k/200/0.3"],
  "loads": ["50%", "80%", "5r/s", "seen"], "loadSeenX": 1.2,
  "slo": {"ttft": {"statistic": "p90", "target": 2}, "tpot": {"statistic": "mean", "target": 0.03}},
  "assume": {"vp": 200000, "a": 0.02}}'
```

Every field but `inputsId` has a default.

| Field | Default | Meaning |
| --- | --- | --- |
| `fleet.prefill`, `fleet.decode` | the recorded counts | The fleet to judge. |
| `shapes` | `["load"]`, or `["measured"]` where no cycle of the load read a shape (a stated `loadSeen`) | Request shapes, at most 6: `measured` (the decode variant's last cycles), `load` (the shape of the cycles the load judged at was read from), or `IL/OL[/hit]` in tokens, `k` for 1024 (`8k/200`, `1k/4k/0.3`). |
| `loads` | `["50%", "80%", "100%", "seen"]` | The tables' rates, at most 8: a share of each shape's fleet knee (`80%`), a rate (`5r/s`), a concurrency (`64c`: the rate at which each shape's fleet holds 64 requests in the system on average, found below its knee; a shape that cannot translate it leaves the row out and lists it in `shapes[].untranslated` with the reason), `seen`, or the load seen grown (`seen x1.5`, also `seen×1.5` or `seen*1.5`): a what-if with its own column and its own verdict in `shapes[].growth`. |
| `loadStatistic` | `p95-modulation` | Which statistic of the source's per-cycle arrival rate to judge at: `mean`, `p95`, `peak`, or `p95-modulation`, the p95 with the 1-minute rate's counting noise taken out (the share of it that readings 15 s apart hold). Not with `loadSeen`. |
| `loadSeen` | the source's rate at `loadStatistic` | The load to judge at, requests per second. |
| `loadSeenX` | none | An alias that adds `seen xN` to `loads`. It never changes the load judged at. |
| `arrivalCV2` | 1 (Poisson) | The arrivals' Ca^2, as a plan's `traffic.arrivalCV2`. |
| `headroom` | the policy's `scaleUpThreshold` | The operating point, a fraction of the fleet knee in (0, 1). Unlike a plan's (0, 1], 1 is refused: the verdict judges at the operating point, and at the knee itself a fleet saturates. |
| `slo.ttft`, `slo.tpot` | the policy's targets | `statistic` (`mean` or `pNN`) and `target` in seconds. |
| `ttftStatistics` | `["p50", "p90"]` | The TTFT statistics the tables print, at most 4. |
| `tpotStatistic` | `p90` | The TPOT percentile printed beside the mean; `mean` for the mean alone. |
| `assume` | none | As for a plan: `vp`, `a`, `promptCV`, `routerHop`, `tpotRatio`, `itlB`, `itlBFromFloor`, `flowControl`, `routerWait`, `loadAwareRouter`. |
| `spare` | `0` | Replicas of each role added to a verdict's `needed` fleet, 0 to 64 (the CLI's `--spare`): `needed.withSpare`. |
| `estimates` | the server's (on with `serve`) | Puts an `estimate` beside every TTFT and TPOT figure of each shape's `table`, its `cell`'s included ([latency estimates](#latency-estimates)). `false` leaves them out. No figure or verdict moves either way. |

The answer:

| Field | Holds |
| --- | --- |
| `source` | What was read: the namespace, the model, the cycle and `totalCycles`, `firstAt` and `lastAt`, and `gaps`: the window's `cycleSeconds` (the lower median of the time between distinct cycles), `expectedCycles` its span holds at that cycle time, `presentCycles`, `missingShare`, the `largestGapSeconds` with `largestGapFrom` and `largestGapTo`, and `flagged` (`WindowGaps`) above 5% missing. `gaps` is absent with fewer than three distinct cycles. |
| `fleet` | The fleet judged: `prefill`, `decode`, their variants, and `prefillFrom`/`decodeFrom` (`recording` or `asked`). |
| `load` | The load judged at (`rate`, the same as `seen`, as a figure that carries the refusal when there is none: `NoTraffic`, or `WindowGapAtPeak`: see below), the load seen and its `source` (`observed`, `asked` or `none`), the `statistic` judged (`mean`, `p95`, `peak`, `p95-modulation`, or `stated`), `cycles` read and `cyclesWithTraffic`, the per-cycle `mean`, `p95` and `peak` (each a 1-minute rate), `p95Modulation` (the p95 less the counting noise a 1-minute rate carries, mean/60 in variance: mean + (p95 - mean) x the modulation's share of the standard deviation), `p95IsPeak` below 20 cycles, and `rolling`, the busiest 2 minutes' mean, idle and failed reads counted as 0, counted in the window's own cycle time (`source.gaps.cycleSeconds` when it misses cycles). |
| `loads` | The tables' rates, in order: the summary's columns. |
| `shapes[]` | One per shape asked, in order. `extrapolated` is true when IL, OL or the prefix-hit rate lies outside the per-cycle means the source saw, with `extrapolatedWhy`. `loadShape` is the shape of the cycles the load was read from (`statistic`, `inputTokens`, `outputTokens`, `prefixHitRate`, each cycle weighted by its request rate; `cycles`, `fromCycle`, `toCycle`), absent with a stated load or when none of those cycles read a shape; for `p95-modulation` it is read at the p95's cycles; `mismatch` is true, and the shape flagged `ShapeLoadMismatch`, when a measured shape's prompt or output length lies more than 20% off it. |
| `shapes[].utilization` | At the load judged: decode's KV fill, batch slots occupied of the fleet's slots, and wait probability; the KV pull on the decode pods (`decode.kvPull`, below); prefill's utilization pooled and on the busiest pod. |
| `shapes[].utilization.decode.kvPull` | On a P/D fleet with a decode line and a KV transfer, with TTFT priced as processor sharing (the default): `utilization`, the pull's load per decode pod, 1 or more where it saturates them and TTFT is refused; `wait`, its mean wait in seconds; `unpriced`, why `wait` is absent: `ttftRefused` (the mean TTFT is refused at the load) or `firstCome` (the prompts are too uneven for processor sharing, first come's larger price is taken, and it prices no pull stage; the TTFT answer's `parts.kvPullUtilization` then reads 0 while this row carries the pull's load); and `setsTTFT`, true where the pull on its own is the larger mean wait in TTFT, which then sits on the decode pods. Absent where no pull is priced, and where the fleet itself is refused. |
| `shapes[].utilization.decode.kvSpread` | Measured, not priced: how unevenly the window's decode pods were filled, on the fleet that ran. Each pod is read at its busiest engine rank, so on a data-parallel pod the mean is the mean of the pods' busiest ranks. Each cycle's ratio is the busiest pod's fill over that mean, read on the cycles with two decode pods or more and a mean fill of at least `MinKVSpreadFill` (0.05 of the cache: under it the ratio is request-count noise). `cycles`, how many were read; `median`, `p95` and `peak`, their ratios; `pods`, the decode pods a cycle read (`median`, `min`, `max`): the ratio grows with the pod count and is of that fleet, not of the fleet a shape is priced at; `atLoad` and `atLoadCycles`, the median over the cycles the load judged was read from, selected by rate as the measured TTFT is (absent with a stated load); `busiestFillPeak` and `meanFillPeak`, the highest busiest-pod fill and the highest mean. `kvFill` is unchanged: the fill the model predicts at the load, which this does not adjust. A busiest peak at the band top beside a mean peak under it is a KV limit the hottest pod met first. Absent where no cycle qualified. |
| `shapes[].capacity` | The prefill, decode and fleet knees, the operating point and the highest rate that holds every target (`maxAtSLO`), each with output tokens a second, what binds it, and `concurrency`, the requests in the system on average at that rate (`unbounded` at a knee; at a knee that is only a lower bound, refused `PastLowerBoundKnee`: at least the knee, requests queue without bound only past the true knee, which is not known). `lowerBound` is true on a rate that rests on a V_P known only as a lower bound (flag `VPLowerBound`): the prefill knee, and the fleet knee and operating point where it sets them; the true rate is at least `value`. A `maxAtSLO` refused `TargetBelowFloor` on a floor priced from such a V_P says the floor can read high, so the target may be reachable. With `prefillVPPlateau`, each of these rows priced from the plateau's V_P carries a `validation` that reads OUTSIDE VALIDATED REGION (flag `VPFromPlateau`). |
| `shapes[].table[]` | One row per load: TTFT at each statistic, TPOT mean and percentile, and `e2eMeanSum`, TTFT mean + (OL - 1) x TPOT mean, a sum of means and not a percentile. `cell` is the row in the summary: the TTFT and the TPOT at the statistics the SLO judges them at (with no target, TTFT p90 and the table's TPOT percentile; the TPOT mean where the percentile is refused; each `statistic` says which), and `mark`, the SLO judged at its own statistics (`met`, `missed`, `missed at onset` for a TTFT past the prefill flow-control onset, `saturated`, `past a lower-bound knee` for a rate at or past a prefill knee priced from a lower bound of V_P and short of decode's knee, never judged saturated, `over target, V_P a lower bound` for a TTFT over its target priced from a lower bound of V_P, whose miss is not known, `unknown`, `no target`). A TTFT priced from a V_P known only as a lower bound (flag `VPLowerBound`, no `AssumedVP`) carries that flag and no bound (`upperBound` is never set, #515): its V_P terms read high and its other terms are point estimates that can read low, so it is neither a point nor a bound. A target it meets is met; one it misses is not known to be missed. `concurrency` is the load at the row's rate as requests in the system on average, by Little's law: `fleet` is `rate` x `e2eMeanSum`, `prefill`, `routerQueue`, `decode` and `decodePerReplica` as in `limits.chosen.concurrency` of a plan; each is refused where the mean it rests on is, and `unbounded` is true at or past the knee or where a mean is refused `Saturated`. A row asked as a concurrency carries `fromConcurrency`: the concurrency asked, the `rate` it translates into, `atKnee` where the fleet holds fewer requests than that below its knee (the label then ends `saturates`), and never `lowerBound` (deprecated: never set, #515). One the fleet does not hold below a lower-bound prefill knee is not translated (`untranslated`). A decode figure (a TPOT, the decode knee) whose load runs more sequences a pod than the most the rows its ITL line was fitted on held carries the flag `BatchBeyondFit` and `batchBeyondFit` (`priced`, `fitted`, in sequences a pod, or an engine rank on a pod of several data-parallel ranks, which `ranks` then counts): the figure is priced all the same, and may read low (a TPOT) or high (the knee). |
| `shapes[].verdict` | `UNDER-PROVISIONED` when the load judged is past headroom times the fleet knee or a target is missed there; `OVER-PROVISIONED` when a role has a replica to spare: one fewer of it holds every target at the load judged, and the role's own knee and target at the peak (`shrink` names the roles); `RIGHT-SIZED` otherwise; `roles[]` is each role's `spare` and `detail` (decode is spare only where one fewer still meets `decodeAtErrorBound`, and `needed` cuts decode no lower); `needed` (on UNDER and OVER, and on RIGHT-SIZED as below) is the cheapest fleet that holds, `{prefill, decode, decodeOnly, alternatives, unmet, maxReplicas, minimizes, gpusPerReplica, gpus, withSpare, decodeAtErrorBound, decodeKneeError}`, by the search `/v1/size` runs (`decodeAtErrorBound`: the decode count when the decode knee reads as high as its label allows, `decodeKneeError` that share, the 0.6B goldens' 0.991 outside every validated region, absent where it is 0; never above `maxReplicas`, which it reads where more would be needed; `alternatives` are other mixes of as many replicas, which may take more GPUs; `minimizes` is absent on a decode-only need and on the fleet judged; `gpus` and `gpusPerReplica` are absent where a counted role's GPUs are not stated, and on a decode-only need `gpus` counts decode alone; `withSpare` is absent with `unmet`; on RIGHT-SIZED it is a mix of fewer GPUs that holds when the roles' GPUs differ, else with a `spare` the fleet judged); each role it cuts also holds its own knee and target at the peak, as a `spare` must, so it cuts a role with no spare only in trade for more of the other, which the summary says ("trading prefill for decode"); `grow` names the roles it adds to, and on OVER can name a role `shrink` names too; `NOT JUDGED` where it would be `UNDER-PROVISIONED` on a load whose cycles ran more than 20% lighter, in prompt or output, than the measured shape priced (the load and the shape priced are of different traffic), or where it would be `RIGHT-SIZED` or `OVER-PROVISIONED` and the measured shape priced is more than 20% lighter, in prompt or output, than the load's cycles (the knee reads high for that load), or, with the load past the operating point, where at the shape priced the fleet priced or a smaller one served more than 1.25x the fleet knee for 3 minutes without a break (the window contradicts the model; over the band's top where that sets the decode knee, never on a lower-bound prefill knee); with no knee, no load, a target its own check cannot price, or a prefill side that does not price (`scope` `decode only`: never right-sized or over-provisioned, and no `maxAtSLO`; `needed` is the decode it takes, `decodeOnly`, and the summary says how many decode hold it and that it is no fleet recommendation); or `OVER-PROVISIONED` where the router measured the TTFT over its target at the cycles of the load judged (`POST /v1/report` only; flag `MeasuredTTFTOverTarget`: a fleet that missed its target has nothing to spare); or a load past the operating point of a prefill knee priced from a lower bound of V_P, short of decode's (the summary gives the knee as "at least" its rate and never says the fleet saturates; past decode's knee too, `UNDER-PROVISIONED` on decode's knee); or a TTFT over its target priced from a lower bound of V_P, where no other target is missed (the summary says the miss is not known and that `assume.vp` prices it). `summary` is one plain sentence, `reason` gives the numbers, and `checks` each fleet tried. `trust` is what the source's self-check says of the verdict: `not trusted: ...` when it rests on figures the self-check found inconsistent (`selfCheck.untrusted`; the report's `exitCode` is then 4, with the verdict still given), `not covered by the self-check: ...` at a rate, fleet or shape it did not test; absent otherwise. |
| `shapes[].growth[]` | One per growth load asked, in order: `load` (`seen x1.5`), `x`, the `rate` judged at, and a `verdict` of the same form. A what-if beside `verdict`, never in its place. |
| `notValidated` | What no run has validated: where the decode knee is outside its validated region (its own `capacity.decodeKnee.validation` says), that inside it read at most +10% and on the 0.6B goldens 30% to 91% high, sized as 99% high; and TTFT is unvalidated. |

Each shape and load is priced from the one replay the inputs resolved: a
report replays nothing.

The load observed is refused `WindowGapAtPeak` when a gap in the source could
hide a busier stretch than any it holds: the gap is at least 2 minutes long
(any gap, not only the largest), and the cycle on either side of it lies in
the busiest 2 minutes (`rolling`) or is the cycle of the highest rate. A
gap's length is the time between the cycles either side of it less one
cycle. The verdict is then `NOT JUDGED`, and the CLI exits 3. A stated
`loadSeen` is never refused.

## The day plan

`POST /v1/dayplan` sizes every bucket of the source's window for its own
rate, as `POST /v1/size` sizes one rate, and sets the replicas the fleet had
beside it. It reads the cycles of the source the `inputsId` was resolved
from: the whole recording, or the whole Prometheus window. For a day, resolve
a 24-hour window. It takes the size's `slo`, `assume`, `headroom` and
`maxReplicas`, and `traffic` with `mix` and `arrivalCV2` only (a rate is a
400: each bucket's rate is its own), and three more. Unlike a size, it needs no
TTFT target: with none in `slo.ttft` or the policy, prefill is not sized,
decode is sized alone, and the missing target adds nothing to `refused`. A
source with no prefill variant is sized too, its pods counted in
`needed.decode`: see [a fleet with no prefill role](#a-fleet-with-no-prefill-role).

| Key | Default | Notes |
| --- | --- | --- |
| `step` | `5m` | A bucket's length, a Go duration from `15s` to `24h`. Buckets start on the step in UTC. |
| `sizeFor` | `p95-modulation` | The rate of a bucket's cycles to size for: `mean`, `p95`, `p95-modulation` (the p95 less the counting noise of a 1-minute rate; the bucket's `rate.p95Modulation`) or `max`. A bucket of fewer than 20 cycles asked for its `p95` or `p95-modulation` is sized for its `mean` and flagged `FewCyclesForP95`; each bucket's `sizedFor` says which. |
| `lead` | the source's | Each role's scale-up lead time, seconds: `{"prefill": 180, "decode": 90}`. A role left out takes the source's: where the inputs carry `fleet.<role>.startLead`, the controller's interval (`detectionSeconds`) plus the larger of `startSeconds` and `startLead.startP90Seconds` plus `warmUpSeconds`; else the start time the source learned (`fleet.<role>.startSeconds`); else 0. An asked lead is the whole lead. |
| `minRequests` | 30 | A bucket with fewer requests is `tooLittleData`, not sized. |
| `experimentalModels` | false | Require the experimental TTFT and TPOT models the inputs were resolved with (`ttftModel`, `tpotModel` in `POST /v1/inputs`, the class table's choice, or a server started with `--experimental-ttft=v2` or `--experimental-tpot=v2`): inputs resolved with no model are refused (400). Left false, the plan is priced with whatever models the inputs carry all the same, as a plan and a size on those inputs are, so the day plan, the fleets table and the What-if agree; with none, the planner's own. `classicModels: true` prices it with the planner's own whatever the inputs carry; asked with `experimentalModels`, it is refused (400). Where the TTFT model prices a TTFT the planner refuses, prefill is sized on it, each such bucket's `limit` flagged `RankMixtureTTFT`. Where a model prices a target the plan asks, each bucket is sized at its own rate and at its own request shape, read over a window around it of at least 16000 requests and an hour (at most 2 hours; `shape.model` gives the window and its mean prompt and computed tokens and computed-token p90, and `shape.promptTokens` and `outputTokens` are then the window's): the TTFT model draws from that window's prompt and computed-token histograms, so a bucket's own prefix hit is priced; the TPOT model keeps its ratio at the window's output lengths, around the planner's mean at the bucket's own. A bucket whose shape lies outside what the TTFT model's fit steps served (mean prompt or computed tokens outside their rate-weighted 5th to 95th percentile, or a computed-token p90 above the largest step's) is sized at the window's shape, flagged `WindowShape` and `ShapeOutsideFit` (`shape.model.outsideFit` says which and the range); one whose window cannot reach 16000 requests is too, flagged `WindowShape` and `ShapeFewRequests`; a note counts each. A bucket at a stated shape or term is the planner's own, and the TPOT model prices a p90 or p95 target, not the mean; a note says, per model, why each bucket it did not price is the planner's. |
| `controllerReplay` | none | Replay mode, or a Prometheus source: also return what the controller, replayed over the recording played back or over the Prometheus window, ordered. `shipped` runs it with its defaults; `planner` with the planner's switches. Anything else is a 400. See [the replayed controller](#the-replayed-controller). |
| `latest` | false | Size only the latest complete bucket: the latest with traffic and at least 0.8 of the median cycles a bucket. It is sized as the whole window's plan sizes it, and `from` and `to` are that bucket's. A note starting `LATEST:` says so. The panel asks for it first. |

A term the source cannot price at any rate is not a bucket's refusal. The plan
probes each shape once at one replica a role. A decode with no line of its
own (`NoLine`) is priced on its model class's prior, through the floor its
window read below the band, flagged `DecodeClassPrior`: that is an answer,
not a refusal. A TPOT it cannot price (`PinnedDefaultB`) is dropped and
decode is sized on the fleet limit; a TTFT it cannot price
(`NoPrefillCapacity`, `NoFixedLatency`, a target under the zero-load floor)
leaves prefill unsized and decode sized alone, on its knee times headroom
(and its TPOT, where that prices). When decode's knee is refused too,
nothing bounds decode: each bucket is answered at the largest count
searched (`maxReplicas`), flagged `NothingKnown` and `SLOUnmetAtMax`. Each
refused term lands in `refused`. Only a rate no fleet within `maxReplicas`
serves is a bucket's own `unmet`.
When any gap of 2 minutes or more has a cycle on either side of it in the
busiest sized bucket (the one of the highest sized rate: the gap cuts into
it, or covers a bucket beside it), the plan refuses the window there (term
`window`, flag `WindowGapAtPeak`): the gap could hide busier minutes than it
read. That bucket is still answered, its need kept as a lower bound
(`needed.atLeast`), flagged `AnsweredRefusal` and `RefusedWindowGapAtPeak`.

The CLI exits 0 when every bucket is answered, including on a prior or a
fallback, flagged. It exits 3 only when the plan knows nothing for some
part of the question, so a script can tell that apart: a bucket answered at
the bound flagged `NothingKnown`, a bucket unmet or refused (`unmet`, or
its pricing past its budget), a TTFT or TPOT term the source refused, which
leaves a role or decode's TPOT unpriced, or no bucket sized at all. Else it
exits 4 when a bucket is not trusted (`summary.counts.untrusted`). A bucket
not covered changes no exit code. It prints the plan either way.

Each bucket is priced at its own observed prompt and output length (rounded
to a 5% grid, so buckets of nearly one shape share their priced fleets), or
at the inputs' shape with `WindowShape` where its cycles read none or the
experimental models (`experimentalModels`) price it at the window's shape
(`ShapeOutsideFit`, `ShapeFewRequests`), or at
`traffic.mix` where the request states it: then `Extrapolated` on every
bucket when the stated length lies outside what the buckets observed.

| Key | What it is |
| --- | --- |
| `from`, `to`, `step`, `sizeFor`, `sizeForSource`, `lead`, `minRequests`, `ttft`, `tpot`, `headroom`, `maxReplicas` | What was planned. `ttft` is absent when neither the request nor the policy sets a TTFT target: prefill is then not sized, and decode is sized alone (`PrefillNotPriced`, and a note). |
| `buckets[]` | `start`, `samples` (cycles), `requests`, `rate` (`mean`, `p95`, `max` of its cycle rates, and `p95Modulation` when sized for it), `sizedFor` and `sizedRate`, `shape`, `status`, `needed` and `limit` (sized: the fewest GPUs, or the fewest replicas where the roles' GPUs per replica are equal or not stated, ties to fewer replicas, then fewer decode, and another mix may serve too; `needed.prefill` absent and `needed.atLeast` true when prefill is not priced, decode then a lower bound), `unmet` and `unmetRole` (beyond the bound), `actual` (the median serving pods of the priced prefill and decode variants), `notServing` (the median of each role's replicas asked for and not serving: replicas that exist and are not ready, starting, unschedulable or held by an admission gate; a pod never created is not in the recording; for a LeaderWorkerSet a replica is a group; absent when none), `settled` (the fleet the deployment last settled at: each role's serving count over the latest two minutes or more in which every replica asked for was serving; capped at the most each role asked for, serving and not serving, at any of the bucket's cycles, so a fleet scaled down is not read as one rolling back; given only where `actual` is below it, the bucket then flagged `BelowSettled`, as in a rolling update or a restart; `actual` stays what served), `controller` (what the controller published, each figure the median over the cycles that carried it: `needed`, X, `llmsm_replicas_suggested`, before the share and limits, with the release hysteresis kept (a replica goes only once demand falls under the scale-down boundary, so it can exceed the bucket's own `needed`); `planned`, Y, `llmsm_replicas_provided`, after them; `short`, by role, the reasons `llmsm_replicas_short` gave; `ttft` and `tpot`, the latency it predicted at the running replicas by statistic, seconds; each absent where no cycle carried it, and `controller` absent where none carried anything: a source with no controller, or one whose series the capture could not read, never 0), `hadLimit` (the limit of the fleet it had, priced whole), `verdict` (`under` when `hadLimit` falls short of the rate, `over` when one replica fewer of either role still serves it, `match`, `refused`; none, with the flag `MeasuredTTFTOverTarget`, where it would be `over` and the router measured the bucket's TTFT over its target), `scope` (`decode only` where prefill was not priced and decode was judged alone), `measuredTTFT` (the router's TTFT in the bucket at the target's statistic, seconds, read off its last cycle; absent with too few requests), `trust` (what the self-check says of the verdict, as a report's `verdict.trust`: `not trusted: ...` when it rests on figures the self-check found inconsistent, the TTFT figures where the bucket priced prefill and the TPOT figures always; `not covered by the self-check: ...` when the bucket was priced at a stated shape, or its sized rate on the fleet it had is not one it tested (an unmet bucket is not tested for coverage); absent otherwise, on a verdict judged on no figure (a fleet with no replica of a role it prices), and on a bucket refused or not sized), `tpotFloor` (where the TPOT target is under the lowest TPOT decode was measured to reach by no more than the decode line's own error, flag `TargetWithinFloorError`: `target` and `floor`, seconds at the target's statistic, and `words`, the same in plain words; the `needed` decode can price that floor, so the target is not met as priced; absent otherwise) and `flags`. |
| `hours[]` | Per UTC hour: the rate over its cycles, `needed` (a fleet that holds every sized bucket of the hour, priced again at each bucket's rate and shape: the cheapest of the buckets' own fleets that holds them all, in the order a bucket's need is chosen, else each role's most over them; `notConfirmed` true where it falls short at one; with `atLeast` where any bucket sized decode alone), `busiest` (the fleet of its one bucket of the highest sized rate, which need not hold a bucket of a lower rate but longer requests), `actual`, each role's median pods over its buckets, `notServing` (for each role, the replicas asked for and not serving in a bucket that had the hour's `actual`, so beside it; absent when none), `unmet` (buckets beyond the bound), and the verdict: `under` when any bucket was under or beyond the bound, `refused` when every bucket with data was refused, `over` when every sized bucket was over; `trust` is its worst bucket's opening words, `not trusted` or `not covered by the self-check`. |
| `summary` | `peakNeeded` (a fleet that holds every sized bucket, as an hour's `needed`; `peakNotConfirmed` as `notConfirmed`), `unreachable` (the start of each bucket unmet because its TPOT target is under the measured floor: no count reaches it, and `peakNeeded` leaves it out) and `unresolved` (each bucket whose TPOT percentile target lies inside the histogram bucket the floor's percentile is read from, flag `TPOTPercentileUnresolved`: no count is shown to meet it, and none is shown not to), each absent where none, `busiestNeeded` and `minNeeded` (the needs of the busiest and the quietest sized buckets), `sizedOnGpus` (the GPUs per replica the search weighed each role by, present only where they differ between the roles), replica-hours and GPU-hours needed and had over the sized buckets (absent when none was sized; prefill's hours and the GPU-hours also when any sized bucket did not price prefill, `counts.prefillNotPriced`), `hadReplicaHoursAll` and `hadGpuHoursAll` over every bucket with data (each bucket counts for the span its samples cover, at most the step, so a bucket the window cuts into is not a whole step), `underHours`, `overHours` (whole fleets judged over), `decodeOverHours` (hours over with decode judged alone: no fleet's waste), `refusedHours`, and the counts, including how many buckets were sized for each statistic, and how many the self-check does not trust (`untrusted`: the CLI's `day-plan` then exits 4) or does not cover (`notCovered`); these two are absent at 0, and absent too when no self-check ran. |
| `searched` | How many fleets the plan priced. |
| `ttftModel`, `tpotModel` | With `experimentalModels`, each model as the inputs fitted it (as in `POST /v1/inputs`), `abstained` saying why one priced nothing; a note counts the buckets each priced. Absent otherwise. |
| `models` | Which TTFT and TPOT models priced the plan, and why: the inputs' `models`. |
| `controllerReplay`, `buckets[].controllerReplayed`, `buckets[].controllerReplayedWarmUp` | Replay mode or a Prometheus source, where the request asks for `controllerReplay`: what the replayed controller ordered. See [the replayed controller](#the-replayed-controller). Absent otherwise. |
| `refused[]` | Every term the source cannot price at any rate, and the busiest bucket refused beside a gap (term `window`), with `role`, `term` (`ttft`, `tpot`, `decodeKnee`, `fleet`, or `window` for the busiest bucket refused `WindowGapAtPeak`), `reason`, `detail`, `hint` (what to do), `effect` (what the plan did instead) and `buckets`. Empty when every term priced. |
| `lead`, `buckets[].held`, `hours[].held`, `summary.heldReplicaHours`, `summary.heldGpuHours` | With a scale-up lead for either role: `lead.prefill` and `lead.decode` (`seconds`, `source`: `request`, `learned`, `seeded` or `none`, and for a lead from the source's start, `terms`: `detectionSeconds`, `startSeconds` with `startStatistic` `p90` or `estimate`, and `warmUpSeconds`); a bucket's `held`, each role's most need over the bucket and every bucket that starts within the role's lead after it ends (a bucket not sized can hold the replicas of one after it); an hour's, each role's most held over its buckets; and the held replica-hours and GPU-hours, each scale-up's replicas counted from one lead before their bucket. All absent with no lead, but `lead` is present when one is asked, even at 0. |
| `notes` | What it does not price: the steady state each bucket is sized at, the scale-up lead it holds ahead, and the prefix hit rate `shape.prefixHitRate` shows, the decode rows', which is not a hit of the prefill pods: a bucket's whole prompt is netted by the prefill pods' computed-token hit, and with the replay's `slo-ttft-prefix-attention` switch on its prefill work is the prompt those pods computed over the bucket's own cycles (the window's where `shape.model` gives the lengths), as a backtest's step's is. A note names the source's gaps when its cycles do not cover its span. |
| `gaps` | The source's gaps, as the report's `source.gaps`. |
| `aggregated` | On a source with no prefill variant only: `role` (`aggregated`, pods that serve prefill and decode on one engine; `decode-only`, a decode variant alone), `provisional` (always true), `ttft`, `tpot` and `knee` (what priced each term, in words, with how many buckets), `podLoad` (how a pod's load moves with the count), `ttftModel` (the aggregated TTFT model as fitted, `abstained` saying why it priced nothing) and `tpotLine` (the aggregated TPOT line as fitted, `unidentified` saying why it priced nothing). See [a fleet with no prefill role](#a-fleet-with-no-prefill-role). |

```bash
curl -s http://127.0.0.1:8080/v1/dayplan -H 'Content-Type: application/json' -d '{
  "inputsId": "'"$ID"'", "step": "5m",
  "slo": {"ttft": {"statistic": "p95", "target": 0.5}, "tpot": {"statistic": "mean", "target": 0.004}},
  "assume": {"vp": 30000}}' | jq '.summary'
```

### A fleet with no prefill role

A source with no prefill variant is an aggregated fleet (`R=agg`: pods that
serve prefill and decode on one engine) or a decode variant alone
(`R=decode-only`). The day plan and the size count its pods, one count, in
`needed.decode` (`answer.fleet.decode`), with `needed.prefill` absent (`0` in
a size). This is new pricing for a fleet type the planner did not size
before: every such answer carries `aggregated.provisional` and a note that
says so, and every bucket the flag `AggregatedFleet`.

Each bucket is priced at its own cycles (the window's, flagged `WindowShape`,
where they read no pods), on models fitted once on the inputs' window, as
the backtest fits them on an aggregated fleet:

- TTFT: the aggregated TTFT model (`rank-mixture-agg`, its classes read
  from the recording and the engines' flags), at the bucket's prompts,
  outputs and accepted drafts, with the bucket's rate split evenly over the
  count. A decode variant alone prices no TTFT.
- TPOT: the planner's decode line at the count, where it prices both the
  TPOT and decode's limit; else the aggregated TPOT line (the axis, KV fill
  or running sequences, read from the data), at the bucket's measured
  shares, the rate split over the count; else the planner's line on a B
  read from the floor below its band (`AssumedITLBFromFloor`, an assumed
  term). The aggregated TPOT line prices the mean only.
- The knee: the planner's decode knee at the count, else the aggregated
  TPOT line's (the rate past which a pod's step has no root), times
  `headroom`.

A pod's KV fill and running batch are not held at what the bucket measured:
both models solve them from the pod's own rate by Little's law, so they fall
as the count grows. A count's limit (`limit`, `boundBy` naming the term that
sets it: `TTFT`, `TPOT` or the operating-point cap) is the highest rate at
which every priced term holds; the bucket's need is the fewest pods whose
limit reaches its sized rate, and one pod fewer misses it.

A term that does not price is dropped and named in `refused` (role
`aggregated`, or `decode` on a decode variant alone), never the count: with
TTFT not priced (`AggregatedTTFTNotPriced`, `DecodeOnlyFleet`; flag
`TTFTNotPriced`) the pods are sized on TPOT and the knee alone, the need is a
lower bound (`needed.atLeast`) and the verdict judges that half alone
(`scope` `decode only`); with TPOT not priced (`AggregatedTPOTNotPriced`)
they are sized on TTFT and the knee; with nothing priced
(`AggregatedNothingPriced`, term `decodeKnee`) nothing is sized. A plan of
such a fleet's pods (`POST /v1/plan`) carries the same figures in
`aggregated`: `pods`, `rate`, `ttftAt`, `tpotAt` and `limit` (with
`withoutHeadroom`, `capApplied` and `binding`), beside the planner's own,
which price no aggregated TTFT. The experimental models a P/D plan is asked
for (`experimentalModels`) do not apply to it.

## The backtest

`POST /v1/backtest` fits the planner on one source and predicts another from
its inputs alone: each step's rate, prompt and output lengths, prompt spread
and serving replicas. Each prediction is set beside the latency the source
measured, the router's histograms where recorded, else the engines'. The task
is in [Check the planner](check.md).

| Key | Default | Notes |
| --- | --- | --- |
| `inputsId` | required | The source fitted on, from `POST /v1/inputs`. |
| `testInputsId` | | The source tested on. Without it, `inputsId`'s source is split. |
| `split`, `fitUntil` | `60%` | Where to split one source: a share of its span, or an RFC 3339 time. The fit is the source read at the split's cycle, resolved as `POST /v1/inputs` resolves it; the test is every cycle after it. |
| `fitBelow`, `testAbove` | | Split by load, in place of `split` and `fitUntil`: the fit is `inputsId`'s recording read again from the steps whose arrival rate is below `fitBelow` alone, and only the steps at or above `testAbove` are judged. Each is a rate in requests per second (`"12.5"`) or a percentile of its side's step rates (`"p50"`, idle steps left out). With `testInputsId`, `fitBelow` reads `inputsId`'s steps and `testAbove` the test's, the two may cover the same hours, and a test step the fit read a cycle of is not judged. A recording source only; one bound alone, or beside `split`, is a 400. |
| `inSample` | false | Price every step of `inputsId`'s own source with the fit as it stands, the steps it learned from among them: no split, and no `testInputsId` (either is a 400). A look at what the planner predicts beside what was measured (replay mode's Live check), not a check of its accuracy: the verdict starts by saying so. |
| `step`, `settle` | `5m`, `2m` | A step's length (`1m` to `1h`), and how long after a change of replicas, and after the test's start, a step is not judged. |
| `stepsBy`, `levels` | `clock` | `levels`: one step per load level, its inputs read from `settle` after the level starts to its last cycle, and measured at that cycle; a level shorter than `settle` plus one cycle has no step. `levels` is the levels, each `{n, start, end, rate, promptTokens, outputTokens}` (the load driver's markers); absent, they are found from the test's rate changes. Not with `fitBelow`. |
| `ttft` | | A target (`statistic`, `target` seconds) to judge each step by, predicted and measured. |
| `arrivalCV2` | Poisson | The test's Ca^2: 1 is random arrivals, higher is burstier. |
| `measured` | `auto` | `router`, `engine`, or `auto`. |
| `assume` | | Terms the fit did not learn, the router's flow control (`flowControl`, `routerWait`) and its balancing (`loadAwareRouter`), as a plan's `assume` (`vp`, `a`, `promptCV` up to 3, `routerHop`, `tpotRatio`, applied at every percentile, `itlB` or `itlBFromFloor`). Every figure they move is flagged. A value a plan would refuse is a 400. |
| `allowConfigMismatch` | false | A test of another model is a 400. A test whose recorded configuration differs from the fit's is a 400 with `reason` `ConfigMismatch`, naming each field: the roles, the flow-control series (read over each side's cycles), and per role the accelerator, GPUs, vLLM release and every engine setting the capacity fingerprint holds (parallelism, dtypes, batch and context limits, speculative decoding, KV connector, prefix caching, checkpoint, image). A setting a side could not read is not compared. True prices it, with the difference in `config.differences` and the notes. A test that is the fit's own source, or starts before the fit ends, is a 400. |
| `ttftModel` | the server's | `rank-mixture` prices TTFT with the experimental per-rank limited processor sharing model, fitted on the fit window ([accuracy](accuracy.md)). `rank-mixture-nl-line` prices with its variant that measures each part of the non-queue time on its own and always fits as `rankMixtureFitSteps` and `rankMixtureStratified` do; its `rankMixture` block adds `zParts` and `fitMean`. Empty is the planner's own, unless the server runs with `--experimental-ttft=v2`. Any other value is a 400. The server reads the per-rank series it needs only with that flag; without it the model abstains. |
| `rankMixtureFitSteps` | false | With `rank-mixture`: fit the KV-deferral lines and the prompt slopes only on steps whose busiest prefill rank is under utilization 0.9, and read the ranks' shares at the priced load ([accuracy](accuracy.md)). The model's `assumed` line says which fit steps it read. Without `rank-mixture` it is a 400. |
| `rankMixtureStratified` | the server's (true) | With `rank-mixture`: read each prefill rank's mean service and its spread from the computed-token histogram itself, not from the rank's own random draws ([accuracy](accuracy.md)). On unless the request sends false, or the server runs with `--rank-mixture-stratified=false`. The answer's `rankMixture.stratified` says which way it priced. |
| `rankMixtureKVHold` | false | With `rank-mixture-nl-line` only (any other model is a 400): read the KV-deferral lines no further than the 0.95 quantile of the fit window's rank utilizations, held past it; `rankMixture.kv.rhoHold` reports it ([accuracy](accuracy.md)). |
| `rankMixtureRemainderSpread` | false | With `rank-mixture-nl-line` only (any other model is a 400): draw the router's remainder from the router's measured request-processing time where the fit window recorded it; `rankMixture.zParts` adds `remainderShapeMean` and `remainderShapeP95`. Without the series the remainder is its line and the assumed line says so ([accuracy](accuracy.md)). |
| `rankMixtureCoordinatorParts` | false | With `rank-mixture-nl-line` only (anything else is a 400): `backtest --rank-mixture-coordinator-parts`. Behind an llm-d coordinator, each step of the TTFT is its own part of the variant's non-queue time, fitted on its own series: the coordinator's own time, the prefill phase's return, the decode phase's routing, the KV transfer and the decode engine's first step. `rankMixture.zParts.coordinator` reports each step's line, its prediction at the fit window's mean prompt (`predicted`) and its measured median (`measured`), and the measured end-to-end TTFT (`endToEnd`). A fit window with any step outside a coordinator layout fits as without it ([accuracy](accuracy.md)). Not validated. |
| `rankMixtureRemainderServer` | false | With `rank-mixture-nl-line` and `rankMixtureRemainderSpread` only (anything else is a 400): draw the router's remainder from the prefill pods' API servers (their render and HTTP handler times against vLLM's end-to-end time) and the router's own work, on the spread's shape, where the fit window recorded them; `rankMixture.zParts.remainderServer` reports the fit, the unmeasured rest's share (`restShare`) among it; with that share over 0.5 a TTFT priced past the fit window's top rate (`topRate`) is flagged `RemainderRestPastFit`. Without the series the remainder is the plain spread, `zParts.remainderServerOff` says why and the assumed line says so ([accuracy](accuracy.md)). |
| `rankMixtureMinFitWindow` | the server's (`12h`) | With a `ttftModel`: the shortest fit window the model prices from, a duration (`2h`); under it the model abstains. A model fitted on a window under 12 h reports `rankMixture.shortFitWindow` and `minFitWindow`, and every TTFT it prices is flagged `RankMixtureShortFitWindow`. Not a duration, or without a `ttftModel`: a 400. |
| `rankMixtureKVWaitMean` | false | With `rank-mixture` only (any other model is a 400): `backtest --rank-mixture-kv-wait-mean`, the KV-deferral wait fitted to the engines' measured mean queue time and the 0.3 s edge; `rankMixture.kvWaitMean` reports it, and every TTFT is flagged `RankMixtureKVWaitMean` ([accuracy](accuracy.md)). Not validated. |
| `rankMixturePerRequestSlope`, `rankMixtureSlowestPod` | false | With `rank-mixture` only (any other model is a 400): `backtest --rank-mixture-per-request-slope` and `--rank-mixture-slowest-pod`. The first moves each request's non-queue part with its own prompt at the slope the fit window's steps show within them, the between-step slope setting the level only, so each step's mean is unchanged; `rankMixture` reports `perRequestSlope`, `perRequestSlopeValue`, `perRequestSlopeBetween`, `perRequestSlopeMeasured`, `perRequestSlopeUncached`, `perRequestSlopeAtBound` and `perRequestSlopeOff`. The second reads the TTFT's p90 and p95 at the slowest pod, by the excess the fit window's per-pod TTFT measures over the pool; `rankMixture` reports `slowestPod`, `slowestPodExcess` and `slowestPodOff`. Every TTFT is flagged `RankMixturePerRequestSlope` or `RankMixtureSlowestPod` ([accuracy](accuracy.md)). Not validated. |
| `rankMixtureStructural` | false | With `rank-mixture` only (any other model is a 400), and not with `rankMixtureMeasuredShape`, `rankMixtureKVWaitMean` or `rankMixturePerRequestSlope` (a 400): `backtest --rank-mixture-structural`. The TTFT is a fixed latency, the router's hop, the step's measured engine queue and a cost for each uncached, device-cached and host-cached token, the costs fitted across the prefill pods within each step and each gated on its n_eff (500); a step that needs a cost not identified is refused. `rankMixture.structural` reports `fixed`, `hop`, `uncached`, `deviceCached` and `hostCached` (each `cost`, `nEff`, `fitted`, `held`, `off`), `rows`, `steps`, `fixedFrom` and `fitMean`. Every TTFT is flagged `RankMixtureStructural` ([accuracy](accuracy.md)). Not validated. |
| `rankMixtureStructuralLevel` | on for `rank-mixture` | Backtests only. Absent, on with `rank-mixture` (provisional: client CV) where no tail switch but `rankMixtureSlowestPod` is given, and off otherwise; a fit window the structural TTFT cannot be fitted on is priced by v2 alone, and the answer says why. `false` turns it off. `true` asks for it: with `rank-mixture` only (any other model is a 400), and alone or with `rankMixtureSlowestPod` only (any other tail switch is a 400): `backtest --rank-mixture-structural-level`. v2 is fitted as without it, and the structural TTFT beside it on the same window; each step's mean is moved onto the structural TTFT's level and each quantile by the same ratio, so each quantile over the mean is v2's. A step either model refuses is refused. `rankMixture.structuralLevel` reports the structural TTFT's fit as `rankMixture.structural` does, its `fitMean` the fit window's at the level. Every TTFT is flagged `RankMixtureStructuralLevel` ([accuracy](accuracy.md)). Provisional: client CV, confirmation pending on two new client days. |
| `rankMixtureMeasuredShape`, `rankMixtureFitP90Closure` | false | With `rank-mixture` only (any other model is a 400): two of v2's tail switches, `backtest --rank-mixture-measured-shape` and `--rank-mixture-fit-p90-closure`. The first draws the non-queue part's shape from its measured parts at v2's fitted level, so each step's mean is unchanged; `rankMixture` reports `measuredShape` and `shapeScale`. The second closes the fit window's own p90 gap after the spread's fit and floors `a0` at the fixed latency the window measures; `rankMixture` reports `fitP90Closure`, `fitP90Before`, `a0Floor`, `a0Floored` and `a0FloorAboveMean`. Every TTFT is flagged `RankMixtureMeasuredShape` or `RankMixtureFitP90Closed` ([accuracy](accuracy.md)). Not validated. |
| `rankMixtureAggChunked` | off | With `rank-mixture-agg` only: `backtest --rank-mixture-agg-chunked`. Prices each aggregated pod's TTFT in the chunked form: the step in progress, a first-come wait and ceil(U / (budget - running decodes)) steps of the step time; refused past the aggregated knee; its fit window's minimum in steps, not hours. Off fits `rank-mixture-agg`'s own forms. `rankMixture.aggregated.chunked` reports what it read ([accuracy](accuracy.md#the-aggregated-model---experimental-ttftv2agg)). It failed its pre-registered score. |
| `rankMixtureAggStructural` | off | With `rank-mixture-agg` only (any other model is a 400): `backtest --rank-mixture-agg-structural`. `on`, `load`, `spread`, `tail` or `cpu` prices each step's mean at the aggregated model's structural level, its quantiles moved by the same ratio or, for `spread`, `tail` and `cpu`, drawn from the step's own histograms; `off` or empty is off; any other value is a 400. A step is priced at its own pods only. `rankMixture.aggregated.structural` reports the fit, and every TTFT is flagged `RankMixtureAggStructural` ([accuracy](accuracy.md#the-aggregated-model---experimental-ttftv2agg)). Not validated. |
| `aggTPOTLine` | the class table's | `backtest --agg-tpot-line`: an aggregated fleet's mean TPOT, where the planner refuses it, from the aggregated TPOT line: `fill`, `seq` or `select`; `off` none; any other value is a 400. Empty is the class table's where the table chooses the TPOT model (`select` on an aggregated fleet, provisional), else none. It needs no `ttftModel`: the line fits its own steps. Each mean it prices is flagged `AggregatedTPOTLine` ([accuracy](accuracy.md#the-aggregated-model---experimental-ttftv2agg)). Provisional. |
| `prefillSlots` | the fit's | The prefill engine's `--max-num-seqs`, read by `rank-mixture`. Without it, the server takes it from the fit's recorded engine flags. |
| `tpotModel` | the server's | `renewal-lognormal` prices the TPOT percentiles with the experimental per-request TPOT distribution, and `renewal-lognormal-per-length` with it as a mixture over the output lengths; the mean stays the planner's. Empty is the planner's own, unless the server runs with `--experimental-tpot=v2`. Any other value is a 400. The server reads the decode series it needs only with that flag; without it the model abstains. |
| `decodeSlots`, `specTokens` | the fit's | The decode engine's `--max-num-seqs` and `num_speculative_tokens`, read by both TPOT models. Without them, the server takes them from the fit's recorded engine flags. |
| `tpotDistMinFitSteps` | the server's (24) | With a `tpotModel`: the fewest five-minute fit steps the distribution fits on, at least 4; under it the distribution abstains. One fitted on fewer than 24 reports `tpotDistribution.shortFit` and `minFitSteps`, and flags every percentile it prices `TPOTDistributionShortFit`. Under 4, or without a `tpotModel`: a 400. The inputs request takes it too, for the main view. |
| `estimates` | the server's (on with `serve`) | Puts an `estimate` beside every TTFT and TPOT figure of each step ([latency estimates](#latency-estimates)). `false` leaves them out. No figure or score moves either way. |

| Key | What it is |
| --- | --- |
| `verdict`, `verdictLines`, `excluded` | The answer, whole and a sentence a line (the span, TTFT, TPOT, the benchmark conditions), and what was not judged. |
| `backtestId`, `banner`, `notes`, `step`, `settle`, `ttft` | The answer's id, its standing in one line, what it rests on, the step and settle in seconds, and the target asked. |
| `stepsBy`, `levels` | With level steps only: `levels` is `source` (`markers` or `detected`), `levels` (how many fell in the test) and `skipped[]` (`n`, `start`, `end`, `reason`). |
| `fit`, `test`, `split`, `loadSplit` | Each side's source, span and cycles, and how one source was split; for a split by load, `loadSplit`: the bounds as asked (`fitBelow`, `testAbove`), as rates (`fitBelowRate`, `testAboveRate`), the steps each side kept (`fitSteps`, `testSteps`), and `fitRead`, the test's steps over its floor left out because the fit read them. |
| `config` | `match`, `differences[]` (`field`, `fit`, `test`), `notCompared` (what a side does not record, the router's version always), `allowed`. |
| `measured`, `measuredNote` | The latency scored against, and what its figures are. |
| `assumed` | The inputs the test did not give: random arrivals, a prompt-length spread not read. |
| `rankMixture` | With `ttftModel`: the model's fit (`model`, `experimental` true, `assumed`), or `abstained`, why it priced nothing: every TTFT is then the planner's own, flagged `RankMixtureAbstained`. Each TTFT it prices is flagged `RankMixtureTTFT` and reads OUTSIDE VALIDATED REGION. Each step carries its checks in `steps[].rankMixture`. |
| `aggTPOTLine` | With an aggregated TPOT line (`aggTPOTLine`, or the class table's): the line's fit. Each step carries its check in `steps[].aggTPOT`. |
| `tpotDistribution` | With `tpotModel`: the fit (`model`, `experimental` true, `assumed`, `c`), or `abstained`, and `test`, its score at the histogram's resolution: `p90Inside` and `p95Inside`, the steps whose predicted percentile fell in the measured one's joint bracket ([how it reads](accuracy.md#where-a-measured-tpot-p90-or-p95-lies-the-joint-bracket)), beside the planner's own (`defaultP90Inside`, `defaultP95Inside`); `p90Below`, `p90Above`, `p95Below` and `p95Above` the steps under and over it; `engineJoined` the steps whose bracket the decode engines' TPOT histogram joined, and `conflicts` the brackets read as the router's own bucket. Each percentile it prices is flagged `TPOTDistribution`, one it abstained on `TPOTDistributionAbstained`. Each step carries `steps[].tpotDistribution` with `p90Inside` and `p95Inside`. |
| `cachedTokenCost` | The fit's phi, priced at every step, as the inputs' `cachedTokenCost` gives it; absent with `slo-ttft-cached-token-cost` off. |
| `steps[]` | `start`, `cycles`, `excluded` (`warmUp`, `scaling`, `noTraffic`, `noMeasurement`, `notPriced`, `otherVariants`, `burst`, `load`: outside a load split's test) with `detail`, the inputs (`rate`, `prefill`, `decode`, `promptTokens`, `outputTokens`, `promptCV`), `requests`, `kneeShare` and `load` (TTFT's band), `decodeKneeShare` and `decodeLoad` (TPOT's), `ttft[]` and `tpot[]` per statistic (`mean`, `p50`, `p90`, `p95`): `predicted` (a figure, with its validation), `bound` (the planner's own upper estimate: the top of its span over V_P and f, or of its band; absent with none), `measured`, `ratio` (predicted over measured), `inRegion`, `aboveHistogram` (measured above the top bucket while predicted under it: `ratio` is over the top bound, and counts as read low), `measuredBucket` (`lo`, `hi`: the bucket a measured percentile fell in where it is too wide to place it, more than 1.2 times its lower edge, or any bucket from 0; the truth is somewhere in it), `outsideBucket` (`under` or `over`: the prediction is more than 20% beyond that bucket's nearer edge, a certain miss; `ratio` is over the nearer edge, a bound that understates the miss, never within, and `under` counts as read low; the bucket is kept beside a refusal, and `pastKnee` reads its edges), `unscored` (`fewRequests`, `aboveHistogram`, `refused`, `notMeasured`, `notComparable`, `unresolvable`: the prediction inside that bucket or within 20% of its edges, so the histogram cannot say whether it is within; shown and not scored; `unsettled`: TTFT only, the step's `unsettled`; `vpLowerBound`: TTFT only, a prediction priced from a V_P known only as a lower bound (flag `VPLowerBound`, no `AssumedVP`) that read high or at most 20% low: it keeps its `ratio` and is scored apart from the point figures, in the summary's `vpLowerBound`, as it is neither a point nor a bound (#515); one read more than 20% low is a miss, scored as a point, and counted in `vpLowerBound` too; a predicted target miss from such a figure counts not judged in `target`); `relaxationSeconds` (the prefill fleet's queue relaxation time at the step's rate, pooled over its pods; absent past the knee or where no prefill knee priced) and `unsettled` (over a fifth of the measurement window, so the window's TTFT is a noisy sample: TTFT not scored); `backlog` and `backlogWait` (requests a fluid queue carries in from a step past the prefill knee, and the mean wait it adds over the step's measurement window to each TTFT predicted; the bound adds the most); `batchBeyondFit` (`priced`, `fitted`: the sequences a pod the step's decode runs, an engine rank's on a pod of several data-parallel ranks, which `ranks` then counts, and the most the rows the fit's ITL line was fitted on held, where it is past them: the mean TPOT's, or on a step past the decode knee the knee's; its TPOT figures carry the flag `BatchBeyondFit`, and its TPOT may read low and the knee high; absent inside the fit's batch); `target` with a target; and, with level steps, `level` (`n`, `start`, `end`, `shape`, `rate`, `settledFrom`, and `share`: how much of the step's measurement window lies inside the level). Each step's inputs are read over the window its measurement covers: the cycles of the measurement's rate window (the router's, recorded with it; else one minute) ending at the step's last cycle. A source with no prefill variant is an aggregated fleet: each step is priced at its pods that serve both roles, its TTFT refused and its TPOT priced from their decode line; where they learned no line because their KV fill never reached the ITL band, the refusal names the highest fill read. A fit and a test of different kinds, one with a prefill variant and one without, is a 400. |
| `summary` | `steps`, `judged`, `excluded` counts, and per statistic over `all` judged steps and `inRegion`: `steps`, `bias` (the median ratio), `medianError` and `p90Error` (of \|ln ratio\| as a share: 0.5 is a factor of 1.5), `coverage` over `coverageSteps` (measured at or under the bound, where there is one), `within` (within 20%), `low` (read more than 20% low); `vpLowerBound`, every step priced from a lower bound of V_P: `steps`, `atOrOver` (measured at or under the figure), `under` (measured over it: the figure read under, strictly), `low` (of `under`, read more than 20% low: scored in `all` as misses; the rest are scored apart, unscored `vpLowerBound`) and `bias` (the median ratio), absent with none; `unscored` by reason, `refused` by the refusal's reason, `pastKnee` (the measured range where it refused as saturated), and `outside` by the envelope's reason; `byLoad[]` the same per load band (`steps` by TTFT's band, `decodeSteps` by TPOT's); `target` the agreement on the target. |

A measured percentile needs 50 requests in the step at p50, 100 at p90 and
200 at p95 (50 for the mean): fewer is `fewRequests`, not scored.

```bash
curl -s http://127.0.0.1:8080/v1/backtest -H 'Content-Type: application/json' -d '{
  "inputsId": "'"$ID"'", "split": "60%", "step": "5m"}' | jq -r '.verdict, .excluded'
```

## Replay mode

`serve --replay NAME` plays the recording NAME back as if it were live (the
page's side: [replay a recording](page-and-commands.md#replay-a-recording-as-if-it-were-live)).
When the server starts, it reads the recording once, in one replay, at
each snapshot. The cursor is ready then. Each snapshot is fitted after it,
one at a time in the background: the one at the cursor first, then the ones
ahead of it, then the ones behind. `GET /v1/replay` reads the cursor.
`POST /v1/replay` moves it and answers the same.

| Key | What it is |
| --- | --- |
| `status` | `warming` while the recording is read (`warmingSeconds` so far), `ready`, or `failed` (`detail` says why). |
| `readSeconds` | How long the read took, once `ready`. |
| `cycle`, `totalCycles`, `at` | The cursor's cycle t, from 1, of all, and its time. `firstAt` and `lastAt` are the recording's. |
| `speed`, `paused` | Recorded seconds a wall second, and whether the cursor stands: a speed of 0, or the last cycle reached. |
| `step`, `snapshots` | The cycles between two snapshots, and the cycles they are at. |
| `snapshotStates` | Each snapshot's `cycle`, `at` and `status`: `queued` (read, its fit to come), `fitting`, `held`, `dropped` (read again when the cursor reaches it) or `failed` (`detail` says why; not tried again). A held one carries `fitSeconds`. |
| `windowSeconds` | The window the Live graphs draw, ending at `at`. |
| `figuresCycle`, `figuresAt` | The newest snapshot at or before t that is held: the figures at t. 0 before the first. |
| `inputs` | The `POST /v1/inputs` body that reads it. Sent as it is, it is a lookup. It is the snapshot's cycle with `selfCheck` false, so its answer is the one a direct request at that cycle gets. |
| `waitingCycle` | The snapshot at or before t where it is not held yet: the figures wait for its fit on `figuresCycle`'s. Absent where it is held. |
| `nextCycle`, `nextAt` | The snapshot after the cursor's, whose figures stand once the cursor reaches it. Absent past the last. |
| `resolving`, `resolved` | The snapshot being fitted or read again, and how many are held. |

The page's Live check is `POST /v1/backtest` with the snapshot's
`inputsId` and `inSample` true: the snapshot as it stands prices every step
of the recording, its own among them, so the check takes its models from
the same pick, on the same state, as every other view. The verdict starts
by saying it is in-sample, no check of accuracy.

A move sets any of `speed` (0 pauses, at most 600), `seekCycle` (from 1;
past the last is the last) and `seekAt` (RFC 3339). A seek comes first, and
the cursor keeps its speed. While the recording warms, a move is a 400.

```bash
curl -s http://127.0.0.1:8080/v1/replay -H 'Content-Type: application/json' -d '{"seekCycle": 2000, "speed": 60}' |
  jq '{cycle, totalCycles, at, figuresCycle}'
```

### The replayed controller

In replay mode the server also runs the controller's decision chain over
the recording, a cycle at a time, up to the cursor. It runs once per
switch set, `shipped` (the controller's defaults) or `planner` (the
planner's switches), and per SLO, the day plan's, and keeps what each
ordered. A day plan of the played recording that sends `controllerReplay`
gets it back:

| Key | What it is |
| --- | --- |
| `buckets[].controllerReplayed` | What the replayed controller ordered over the bucket's cycles, as `buckets[].controller`: `needed` (X), `planned` (Y), `short`, and `sizedBy` and `paths`: by role, every analyzer whose need the composite chose X from on any of the cycles, and every decision path that chose it (`C0-agree`, `C1-single`, `C4-no-signal`), each sorted; a listed analyzer missing from `sizedBy` sized nothing there. The panel's why line names them. No `ttft` or `tpot`. Absent where the replay has not reached the bucket. |
| `buckets[].controllerReplayedWarmUp` | True where some of those cycles are a warm-up: the replay starts with nothing learned, and is learning the ITL line, from its first reading until the line is usable. |
| `controllerReplay` | `label` (`controller (replayed, no quota/inventory)`), `set` and `setLabel`, `slo` (the SLO it was replayed at: `ttft` and `tpot`, each `statistic` and `seconds`, and `unstated`, the plan's targets a controller's policy cannot state), `status` (`replaying`, `done`, `failed` or `unavailable`; `detail` says why for the last two), `caughtUp` (false while it is still replaying toward the cursor), `cycles` replayed up to the cursor, `through` (the last one's time), `warmUpCycles` and `warmUpThrough` (the last warm-up cycle's time). After a seek back the replay keeps the cycles past the cursor, but these count to the cursor. |

The replay is not the controller in your cluster. It has no quota, no node
inventory and no router source, and it uses the default variant cost. It
does file the scale targets the recording holds, each variant's engine
parameters (batch cap, step budget, ranks), before the cycle that follows
them, as the controller files them before it analyzes. The two sets often give the same X and Y: on days bound by
the KV cache, the switches they differ in rarely move them.

The replay runs at the day plan's SLO, as a controller whose SLO someone
set to it: each target it carries takes the place of the recording
policy's own, a policy with none gets them, and the `slo` analyzer is
listed beside `saturation` where the policy lists neither. Decode is then
sized to the TPOT target, as the controller sizes it. Only what a policy can
state is carried: the TPOT target as a mean, and the TTFT target at a whole
percentile from p50 to p99; any other is named in `slo.unstated`, and the
policy's own target, if any, stands. The page sends its SLO with every day
plan, so it opens at the policy's SLO, or the server's `--ttft-target` and
`--tpot-target` where the policy sets none.

A day plan at an SLO not replayed before starts a replay of its own from the
recording's first cycle: `caughtUp` is false, and `buckets[].controllerReplayed`
is absent past `through`, until it reaches the cursor. The server keeps the 8
replays asked for last; one asked again is read, not replayed again. On a
24-hour lab recording of 5,840 cycles, a new SLO took 10 to 13 seconds to
replay to the end with the controller as shipped, and about 24 seconds with
the planner's recipe.

On a Prometheus source the server replays the controller over the window
the inputs read, in the background, once per inputs id, switch set and SLO
(the last 8 kept). `caughtUp` is false until it reaches the window's end.
It reads the window's recording the inputs captured, kept for the last two
windows, so Prometheus is not read again. A window that carries the
controller's own series has `status` `unavailable`: the replay is never
mixed with them. A replay that cannot open the window, finds no cycle of the
model, decides nothing, or runs past `--plan-budget` has `status` `failed`,
no `buckets[].controllerReplayed`, and `detail` says why.

A day plan of a recording not played back, or of a recording from a server
not in replay mode, has `status` `unavailable`. The replay's figures are kept in memory only; the
planner serves no `/metrics`, so no scrape sees them.

## The self-check

`POST /v1/inputs` self-checks the source by default (`selfCheck`, true
unless the server was started with `--no-self-check`): the answer's
`selfCheck`, and the report's and the day plan's, carry it. `selfCheck` false
turns it off for that source.

| Key | What it is |
| --- | --- |
| `status` | `ok` (the page and the CLI say "held on its own steps"), `weak`, `inconsistent` or `notRun` ([the rules](check.md#the-self-check-beside-every-answer)). |
| `line`, `why`, `trust` | The result in one sentence, what made the status, and which figures not to trust. |
| `ttft`, `tpot` | Each figure scored over the folds at its `statistic`: the mean (the histogram's sum over its count) when scored in 6 steps or more, else the p90, else the p50 (the first scored in 6 or more; with none, the one scored in the most); `steps`, `within`, `bias`, `low`, `judged`, `overloaded`, `pastKnee` (what the fleet measured where the planner gave no figure), `refused`; `levels` (the independent load levels the steps fall in), `withinBound` (the within share's lower bound over a bootstrap of the levels), `minRatio` (the lowest step's ratio), `nearKnee` (`steps` at 0.8 to 1.0 of the knee and the `worst` tenth's ratio), `nearKneeUnsettled` (TTFT only: steps there left unscored as `unsettled`, which `nearKnee` does not hold), `servedPastKnee` (TTFT only: steps called overloaded that the fleet served unqueued), `vpLowerBound` and `vpLowerBoundUnder` (TTFT only: steps priced from a lower bound of V_P, and those of them that read under the measured figure; those read high or at most 20% low are scored apart, so no rule reads them, and those read more than 20% low are scored as misses; with 6 or more, the rule `ttft-vp-lower-bound-under` fails where more than half read under; absent with none; `upperBound` is deprecated, never set). |
| `untrusted` | With `inconsistent`: the figures not to trust, `ttft` and or `tpot`. A report's verdict that rests on one says so in `verdict.trust`, and the report's `exitCode` is 4 (3, a verdict not judged, takes precedence). A day plan's bucket says so in `buckets[].trust`, and `day-plan` exits 4 (3 takes precedence). |
| `covered` | What the check tested: `rateLo` and `rateHi` of its judged steps, and the `fleets` they ran. A report's verdict at another rate, fleet or shape says `not covered by the self-check` in `verdict.trust`. |
| `folds[]` | Each cut: `fitTo`, `testFrom`, `testTo`, `judged`. |
| `checks[]` | Each rule: `name`, `passed`, `detail`. |
| `issueUrl` | With `inconsistent`: a new-issue page prefilled with diagnostics that hold no name, no rate and no recording, for the user to review and file. |
| `seconds` | What the self-check took, its fits' replay apart (shared with the answer's). |
| `stated` | The answer's stated inputs the recording was replayed with (`--assume-itl-b floor`, `assume.promptCV 0.06`), named as the question's source names them. Absent with none. |
| `withoutStated` | The answer's stated inputs the self-check ran without: a TPOT ratio, stated lengths, the CLI's opt-in switches set off their defaults, and on a report or day plan from the server every stated term and Ca^2 (the source's self-check ran before them; a report's shapes are not listed). The line says so. Absent with none. |

## Predict and compare

The backtest in two steps, for a check where the planner never holds the
latency it is scored against. The task is in
[Check it blind](check.md#check-it-blind-predict-now-compare-later).

`POST /v1/predict` takes `inputsId` (the fit), `windowInputsId` (the window
to predict, its latency taken out or not: none is read), and the backtest's
`step`, `settle`, `arrivalCV2`, `assume` and `allowConfigMismatch`, plus
`measureWindow` (each step's inputs are read over it: by default the
router's rate window, which a stripped window keeps where the router
measured TTFT, else one minute, the engines'). It answers the prediction file: `kind`, `format`,
`plannerVersion`, `whatifSchema`, `madeAt`, `model`, `fit`, `window`,
`step`, `settle`, `measureWindow`, `arrivalCV2`, `config`, `assumed`,
`notes`, `steps[]` (a backtest's steps, predicted only; a step's `unsettled` is set from its rate and inputs alone, so a compare leaves that step's TTFT unscored whatever was measured), `inputsHash` (the
SHA-256 of every step's inputs) and `predictionHash` (the SHA-256 of the
file with this field empty).

`POST /v1/compare` takes `prediction` (the file, as JSON), `inputsId` (the
same window measured, latency included), and optionally `ttft` and
`measured`. It answers a backtest. A file that does not match its own hash,
an unknown field, a measured window whose cycles or load differ from the
predicted one, a window measured over another rate window, or one with no
latency is a 400.

## Errors

Every error, whatever its status, has the same shape. An error a client can
act on also has a `reason`:

```json
{"schemaVersion": 1, "error": "slo.ttft.statistic \"p100\", want mean or a percentile from p1 to p99.9 (p90)"}
```

| Status | When |
| --- | --- |
| 400 | A field asked wrongly; the message names it. With `reason` `ConfigMismatch`: a backtest whose test ran another configuration than its fit; the message names each field, and `allowConfigMismatch` scores it anyway. |
| 401 | `--auth=kubernetes` and no token, or a token TokenReview does not accept. |
| 403 | A Host that is not a loopback name with `--auth=none`; a namespace not in `--allowed-namespaces`; with `--auth=kubernetes`, a user not allowed the path or the namespace; an upload without `--allow-upload`. |
| 404 | An unknown path, or an `inputsId` the server no longer holds: resolve the inputs again. |
| 413 | An upload past a bound, or an upload that would take too much memory loaded: [Upload a recording](#upload-a-recording). |
| 415 | A `Content-Type` other than `application/json` (for an upload, other than `application/octet-stream` or `application/gzip`). |
| 500 | Anything else. A failed authentication review is a 500 that names no client error; the error goes to stderr. |
| 503 with `Retry-After: 1` | The server is busy: it prices as many plans at once as it has CPUs, and two inputs at once. Ask again. |
| 503 with `reason: PlanBudgetExceeded` | The plan ran past `--plan-budget`. See below. |
| 503, no reason | The request ended (its client went away) before it was priced. |

Reading a request may take 30 s, and an idle connection is closed after 2
minutes. Once its body has arrived, a request that computes (`POST /v1/inputs`,
`/v1/plan`, `/v1/size`, `/v1/report`, `/v1/dayplan`, `/v1/backtest`,
`/v1/predict`, `/v1/compare`) may run for 30 minutes: loading a day-long
recording takes minutes. Any other response may take 10 minutes, and an upload
has its own 15. A proxy in front of the planner must wait as long
([OpenShift](in-cluster.md#long-recordings-load-slowly)).
[Fixes for each](troubleshooting.md#api-errors).

### The plan budget

A plan still being priced when `--plan-budget` (default 5 minutes) runs out
stops at its next figure and is a 503, with no `Retry-After`:

```json
{"schemaVersion": 1, "error": "the plan was not priced within the server's plan budget of 5m0s, and was stopped: ask without the per-bucket view (on the planner page, untick \"Show if all traffic were bucket b\") or with fewer bucket edges, or start the server with a larger --plan-budget", "reason": "PlanBudgetExceeded"}
```

- Nothing of the stopped plan is kept: asking again prices it again from the
  start. The page does not ask again on its own.
- The advice fits the route. A day plan says to ask with a longer `step` or
  over a shorter window, or to run `capacity-planner day-plan`. A backtest,
  a prediction or a report says to ask over a shorter window. Every route
  names `--plan-budget`.
- A day plan rarely ends this way. Each bucket gets an equal share of the
  budget left. A bucket that runs past its share is flagged
  `BucketBudgetExceeded` and refused with term `budget`, and the other
  buckets are answered. Such a plan is not cached.
- `"latest": true` on a day plan sizes only the latest complete bucket
  (the latest with traffic and at least 0.8 of the median cycles a bucket),
  as the whole window's plan sizes it. The panel asks for it first, so its
  figures for now appear before the full plan lands.
- The budget is checked between figures, so a plan can run past it by one
  figure, normally milliseconds.
- A size's search is not under the budget; only the plan it answers with is.
- A request for a plan already being priced waits for it and shares its clock,
  so it can be refused sooner than its own budget.
- The most is 9 minutes, well inside the 30 minutes a plan's request may run,
  so the refusal is written before the connection closes, even for a backtest
  that first loads a recording. A negative value or one above 9m stops the
  server from starting.

A cold plan of the worked recording takes under 20 s.

## Where a request's time went

Every response from the API's routes, errors and the page included, has a
`Server-Timing` header. A request refused by authentication or by the loopback
check has none. Your browser's developer tools show it under each request's
timing:

```text
Server-Timing: curves;dur=812.400;desc="n=1", limits;dur=95.100;desc="n=1", plan;dur=40.300;desc="n=1", other;dur=0.600, total;dur=948.400
```

- Each entry is one stage's own time in milliseconds, and `n=` is how often it
  ran. A stage inside another is not counted twice, so the entries add up to
  `total`.
- `total` is the request's time in the server, up to the response's header.
  `other` is the part of it that no stage named.
- A cached answer names no pricing stage. `wait` means the request waited on
  another request doing the same work (an open, a plan, a size, a curve set or
  a limit entry) and was answered its result.
- The header holds only fixed stage names and numbers: no source, recording,
  namespace or model name.
- It costs about a microsecond a request.

The stages, and what each covers, are listed in the
[developer guide](../../developer-guide/capacity-planner-serve.md#where-a-requests-time-goes-server-timing).

## In a container

The release image's entry point is `capacity-planner`, and its default command
is `serve --listen 0.0.0.0:8080 --listen-all-in-container --recordings /recordings`.
`/recordings` is empty; mount a directory over it, run as yourself (recordings
are written readable by their owner only), and publish the port to the host's
loopback only. [Get the planner](README.md#get-the-planner) has the command.

Never run the default command with `--network host`: the server would listen
on every interface of the host. Give the command yourself, with
`--listen 127.0.0.1:8080` and without `--listen-all-in-container`
([In a container](install-options.md#in-a-container)). For a browser in a Kubernetes
Pod, see [Run it in a cluster](in-cluster.md); for API clients, use
`--auth=kubernetes` with TLS.

## Kubernetes authentication

With `--auth=kubernetes` the server:

1. checks the bearer token with a TokenReview (missing or not accepted: 401);
2. asks a SubjectAccessReview for `get` on the non-resource URL `/whatif` plus
   the path, for every method: `POST /v1/plan` is `get` on `/whatif/v1/plan`,
   and the page is `/whatif/` and `/whatif/page/*` (not allowed: 403). An
   upload, `POST /v1/recordings`, is `post` on `/whatif/v1/recordings`: add a
   rule with `verbs: ["post"]` for the users who may upload. A learned
   state imported, `POST /v1/state/import`, is `post` on
   `/whatif/v1/state/import` too;
3. for a `prometheus` source, also asks for `get` on `pods` in its namespace.

Reviews are reused for 30 s. The client comes from `KUBECONFIG`,
`~/.kube/config` or the in-cluster config; serve reads a kubeconfig only with
`--auth=kubernetes`. The path keeps the command's old name, so RBAC written for
an earlier release still applies.

The server reads Prometheus with its own credentials, so a namespace must be
both in `--allowed-namespaces` and allowed to the user. The RBAC for a group
`planners` and a ServiceAccount `planner`, reading the namespace `llm`:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: capacity-planner
rules:
- nonResourceURLs: ["/whatif/*"]
  verbs: ["get"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: capacity-planner
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: capacity-planner
subjects:
- apiGroup: rbac.authorization.k8s.io
  kind: Group
  name: planners
- kind: ServiceAccount
  name: planner
  namespace: llm
---
# One Role and RoleBinding per namespace in --allowed-namespaces.
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: capacity-planner-reader
  namespace: llm
rules:
- apiGroups: [""]
  resources: ["pods"]
  verbs: ["get"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: capacity-planner-reader
  namespace: llm
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: capacity-planner-reader
subjects:
- apiGroup: rbac.authorization.k8s.io
  kind: Group
  name: planners
- kind: ServiceAccount
  name: planner
  namespace: llm
```

The server's own identity needs `create` on
`tokenreviews.authentication.k8s.io` and
`subjectaccessreviews.authorization.k8s.io`, as `system:auth-delegator`
grants.

Start the server; it runs in the foreground:

```bash
bin/capacity-planner serve --auth=kubernetes --listen 0.0.0.0:8443 \
  --tls-cert-file tls.crt --tls-key-file tls.key \
  --prometheus https://prometheus.example:9090 --kube-state-metrics --namespace llm
```

Then, in another terminal:

```bash
TOKEN=$(kubectl -n llm create token planner)
curl -s --cacert ca.crt https://planner.example:8443/v1/inputs \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"model": "qwen3-32b", "source": {"kind": "prometheus", "namespace": "llm"}}'
```

A token minted for another audience (`kubectl create token --audience capacity-planner`)
is accepted only when the server is started with `--token-audiences capacity-planner`.

A browser does not send a bearer token by itself: open the page through a
proxy that adds one. The page reaches its files and the API by relative paths,
so a proxy may serve it under a prefix; open it with the trailing slash
(`/planner/`, not `/planner`).
