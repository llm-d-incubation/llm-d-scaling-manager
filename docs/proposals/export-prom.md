# Loading a planner export without Prometheus

**Status:** proposal, 2026-12-30. A tool is built beside this document: `hack/export-prom/`.
It is optional; the documented load path (`hack/promjson-to-openmetrics.py` →
`promtool tsdb create-blocks-from openmetrics` → a local Prometheus) stays as it is.

## Problem

A manual recording (the curl-and-jq path in
[Record a window](../guides/record-for-capacity-planner/)) is a folder of JSON
query answers: one file per metric per time chunk, holding the raw samples the planner
reads. To answer `capacity-planner capture`, the folder has to be turned into something
that speaks the Prometheus query API. Today that is three steps and two extra binaries:

1. `hack/promjson-to-openmetrics.py` merges every answer file into one OpenMetrics text
   file. Every sample is written out with its full label set repeated as text, so the
   intermediate file is much larger than the export, and it is written and read whole.
2. `promtool tsdb create-blocks-from openmetrics` parses that text and writes TSDB blocks.
   It holds the parsed series in memory and refuses a duplicate timestamp, so the
   converter has to deduplicate first.
3. A Prometheus server is started on the blocks, with a retention longer than the data's
   age and with `--query.lookback-delta` set to the converter's value. Only then can
   `capacity-planner capture --prometheus http://127.0.0.1:9091` read the window.

That path works and is exercised by checks, but it costs a converter step, a large
intermediate file, a backfill that needs memory in proportion to the window, and a
Prometheus binary on the loading machine. Its behaviour is also tied to whatever
Prometheus binary the reader has: the guide pins `promtool` at 2.54.1, but the server is
"the Prometheus release, or the `quay.io/prometheus/prometheus` image".

The planner itself does not need a database to read a window. Its `capture` command
calls only `/api/v1/query_range` on the Prometheus client it is given
(`internal/whatifsource/window.go`, `windowAPI.fetch`), and the expressions it sends use
a narrow slice of PromQL: `rate` and `increase` over `[1m]` and `[5m]`, `*_over_time`,
`sum`/`avg`/`max`/`min`/`count by`, `label_replace`, `and`/`or`/`unless on(...)`,
`group_left`, comparison filters, `{__name__=~...}` and plain selectors read through the
lookback. There are no subqueries, `offset` or `@`, no recording rules and no metadata,
labels or series API calls.

## Goals and non-goals

**Goals**

- An optional tool, `hack/export-prom/`, that answers the Prometheus HTTP query API
  (instant and range queries) directly from a planner-export folder or a `.zip` of it,
  so `capacity-planner capture --prometheus http://127.0.0.1:PORT` reads the export as it
  reads a live Prometheus.
- The same answers as the old load path, bit for bit: same series, timestamps and
  float64 values. The tool embeds the Prometheus engine at the version the guide's old
  path loads (`github.com/prometheus/prometheus v0.54.1`, the engine of Prometheus
  2.54.1) and reproduces the old path's lookback, deduplication and refusals.
- Bounded reads with a measured index and surfaced conflicts. At startup, one streaming
  measuring pass reads every metric file once: it validates each file, drains every member
  to EOF (trailing bytes and zip CRC included), records measured sample timestamp ranges,
  series/sample counts and gap statistics, pools the gap histogram over all files for the
  converter's lookback rule, and counts duplicates, conflicts, out-of-order samples, label
  anomalies and malformed series, reporting totals and up to 5 examples per class. It
  keeps only per-file numbers plus a bounded sliding window of compact chunks for
  cross-chunk overlap detection. Queries then read only the chunks whose measured range
  overlaps what they need. The startup cost is therefore time proportional to the export
  size, with bounded memory and concurrency; `pack` verifies its output with the same
  pass, and `--preflight` re-reads every file for label sets when asked.
- Bounded memory that does not grow with the window length: chunked decoding, a
  byte-bounded cache of compact decoded chunks, a cap on concurrent decodes, and a Go
  runtime soft memory limit.
- It stays optional: its own Go module under `hack/`, so the main module's `go.mod` and
  `go.sum` do not change, and the capacity planner's code does not change.

**Non-goals**

- No change to the capacity planner, its flags or its recording format.
- No replacement of the old load path: it remains documented as the alternative.
- No general-purpose Prometheus: no TSDB, no ingestion, no recording rules, no
  `/api/v1/series`, labels, metadata or admin APIs, no exemplars, no native histograms,
  no remote write or read. Unknown paths answer 404.
- No reconstruction of series staleness markers. A series that ended is read for up to
  the lookback, exactly as the old path does; fixing that would change the recording.
- No archive format beyond a directory and a `.zip`. The zip reader is behind a small
  source interface, so another seekable format can be added later.

## Design

The tool is a single `main` package with no storage engine of its own. It puts a
file-backed `storage.Queryable` behind the upstream PromQL engine (`promql.NewEngine`)
and serves the Prometheus HTTP query API over it.

### Data sources

A directory or a `.zip` archive is listed cheaply and read member by member without
extracting it.
Members may sit at the archive root or under one top-level folder (`planner-export/`).
`._*` files and non-JSON members are ignored, as the converter does, and every ignored
member is reported at startup with its name, size and reason. A member that looks like a
metric chunk file case-insensitively or with an extra suffix (`.JSON`, `.json.gz`) is
refused at startup instead of being silently ignored. `.tar`, `.tgz` and `.tar.gz` are
refused with an explanation: they have no index and are not seekable, so reading one
member means reading every byte before it; extract one or repack it as a `.zip` with
`export-prom pack`. Zip members compressed with zstd (`klauspost/compress/zstd`, already
in the Prometheus module graph) are supported as well as deflate.

### Startup measuring pass

At startup, before listening, the tool lists the members and parses each `.json` basename
as `METRIC.CHUNKSTART.json`. It applies the converter's checks from file names: every
metric group must have the same set of chunk starts (a missing chunk refuses startup
unless `--allow-missing-chunks`, which prints each missing chunk's uncovered measured time
range), and a `.json` file whose name does not fit the pattern is refused with the
converter's wording, because a chunk missing beside it could not be found.

It then reads every metric file once, streaming through the same parser, at most
`--max-decodes` files at a time, draining every member to EOF requiring only whitespace
so trailing bytes and zip member CRCs are checked. For each file it records the measured
minimum and maximum sample timestamp over all series, the series count, the sample count,
and per-series gap statistics. The gap histogram is pooled over all files, including gaps
spanning chunk boundaries, exactly like the converter's lookback rule; per-family median
intervals are printed and any chunk whose own median differs from the pooled one by more
than 2× is reported. In the same pass it runs the converter's file-level content checks on
every file — status `success`, resultType `matrix`, a `__name__` on every series, no
native histograms, and agreement between a file's `__name__` and its metric group's name
— and refuses startup naming the file on the first failure. Empty-valued labels are
dropped like Prometheus, duplicate JSON label keys keep the last value like the
converter, and invalid UTF-8 label strings are normalized with Python's
`errors="replace"` semantics. File names replace `:` with `_`, so the metric name comes
from the JSON. A progress line is printed to stderr and the startup log gives the total
index time and file count; the startup banner lists the served endpoints and the measured
counts (metrics, files, chunks, series, samples, coverage).

Default policies stay the converter's (later sample wins for duplicate timestamps, within
a file and across chunks) but nothing is silent. The pass counts and prints totals with up
to 5 examples each for: within-file duplicate timestamps (identical values vs conflicting
float64 bits), out-of-order samples, duplicate label sets within a file, cross-chunk
overlapping samples (identical edge samples counted only; conflicting values reported with
both files and values), duplicate JSON label keys, label collisions after dropping
empty-valued labels, invalid UTF-8 label strings, malformed series (missing `values` or
using `value`), sub-millisecond timestamps, metric groups with zero samples, and files
whose samples start before their file-name start. Cross-chunk overlaps are detected with
a sliding window of compact previous chunks per metric group, in measured minT order,
dropping a predecessor once a new chunk starts after its maxT; a group whose file-name
order was not measured minT order is re-checked in measured minT order.

Only per-file numbers and the bounded overlap window are retained, so memory stays
bounded. The cost is one full read and sample parse of the export at startup, with time
proportional to export size; in exchange chunk selection prunes only by measured sample
ranges, malformed files are refused at startup rather than at query time, and conflicts
and anomalies are visible. `--preflight` prints the export summary and re-reads every file
for distinct label sets.

### The export-backed store

`Select` splits the matchers into the `__name__` matchers and the rest, picks the metric
names from the index, and picks the chunks whose measured sample range
`[min, max]` overlaps `[hints.Start - lookback, hints.End]`; a file with no samples is
never selected. Only those chunks are decoded. Series whose label sets match the matchers
are grouped by label set across chunks, in ascending chunk-start order. A chunk edge can
repeat a sample (a range selector includes its end, and on Prometheus 2 its start too);
the converter keeps the later occurrence, and the store reproduces that rule, both across
chunks and within one file (and the measuring pass reports it when values differ). Series
are returned sorted by label set, as the Prometheus TSDB path returns them. A series with
more than 65535 samples in one file (the XOR chunk's 16-bit counter) is split across
several XOR chunks rather than refused; zero-sample series are dropped consistently from
`Select` and the label queries.

The engine runs with the Prometheus 2.54.1 server defaults: `MaxSamples` 50,000,000,
`Timeout` 2m, `NoStepSubqueryIntervalFn` 1m, `EnableAtModifier` and
`EnableNegativeOffset` true, per-step stats off. `LookbackDelta` is the difference from
the old path that matters most: a plain selector may take the latest sample of a series
up to the lookback before an evaluation time, and the old server receives the converter's
value as `--query.lookback-delta`. The tool takes `--lookback` when given; when it is
omitted it computes the converter's rule (4 × the slowest metric family's median scrape
interval, round-half-to-even) from the pooled gap histogram measured over all files,
including gaps spanning chunk boundaries, and prints it at startup with the per-family
intervals. An explicit `--lookback` below 2× the slowest measured family interval prints a
warning (it never refuses). The check asserts the printed value equals the old server's
flag before comparing answers.

### Decoded chunks, cache and memory

A decoded chunk stores each series as a Prometheus XOR chunk (`tsdb/chunkenc`) with its
label set interned and shared across chunks. An LRU bounded by `--cache-mb` (default 256)
accounts real bytes — XOR bytes, series metadata, interned label sets and overhead — and
evicts least-recently-used chunks and unreferenced label sets; eviction drops only cache
references, so in-flight queries keep their chunks alive through the garbage collector.
`Select` returns series whose iterators read the cached XOR chunks directly, merging
entries in chunk order and clipping to the query window, with no per-query sample copy.

A member is parsed incrementally from its source reader through a fixed-size buffer, never
read whole into memory, both in the startup index pass and on query decodes. At most
`--max-decodes` file scans or chunk decodes (default 4) run at once, and concurrent
requests for the same chunk share one decode (singleflight). `--mem-limit-mb`
(default 2560) applies a Go runtime soft memory limit with `debug.SetMemoryLimit` unless
`GOMEMLIMIT` is set in the environment; the startup log prints the limit in effect. It is
a GC target, not a hard cap.

### Time slicing

A range query is evaluated in slices of at most `--slice` (default 1h) of evaluation time,
aligned to the step grid. Every planner expression depends only on samples in
`[t - max(range, lookback), t]`, and the engine trims each selector to its own window, so
slicing changes no value, with one exception: an expression using `@ start()` or
`@ end()` refers to the whole range's bounds, so such a query is not sliced. The slice
results are merged by label set, samples concatenated in time order, and series sorted as
the engine sorts a matrix. Memory for one query is therefore bounded by one slice's
selected series plus the cache, not by the window length. `--slice 0` disables slicing.

### Startup self-check and warnings

Before the listener accepts connections the tool runs checks with the real engine and
store: an instant query of one counter sample returns that exact stored value (labels and
float64 bits); `rate(...[5m])` over ten minutes returns finite values;
`histogram_quantile` over a `_bucket` metric succeeds when the export has one; and the
stored-value check runs on every metric group, on the group's first and last chunk by
measured extents (minT and maxT), verifying against the merged stored value when a
later-wins conflict applies. A failure prints the reason and exits non-zero. There is no
flag to bypass it: a failure means the export is broken or unsupported. The startup banner
lists the served endpoints (`/api/v1/query`, `/api/v1/query_range`) and the measured
counts. A query selector whose `__name__` matches no indexed metric adds a JSON `warnings`
entry to that query's response.

### HTTP API and encoding

`/api/v1/query` and `/api/v1/query_range` accept GET and POST form parameters with the
Prometheus 2.54.1 parameter rules and limits (the 11,000-point range limit, `end < start`,
`step <= 0`, optional `timeout` and `lookback_delta`), error types and HTTP codes
(`bad_data` 400, `execution` 422, `timeout` 503, `canceled` 499, `internal` 500), and the
Prometheus JSON response shape and float/timestamp encoding (`NaN`, `+Inf`, `-Inf` as
those strings). Every other path answers 404 with a JSON error body and logs the path to
stderr. `--log-queries FILE` records each request as one JSON line, and on SIGINT/SIGTERM
the server prints the metric names queries asked for that the export does not have.

### pack

`export-prom pack` streams a directory, `.tgz`, `.tar.gz` or `.tar` once and writes a
`.zip` holding only the files an export needs under `planner-export/`: the metric chunk
files and the kit files `window.txt`, `window.export.txt`, `epp-config.yaml`,
`restarts.txt` and `policy.yaml` (the guide's describe step packs a scaling policy as
`policy.yaml`, and its load step reads it). `._*` and other files are skipped and every
skipped file is named with its size and reason; a skipped file ending in `.json`
(case-insensitive) or looking like a metric chunk is refused with a non-zero exit and no
output zip left behind. Members are compressed in parallel with zstd (default) or deflate,
and each carries its source CRC32. After writing, `pack` re-opens the zip and runs the same
measuring/index pass over it, comparing file count, sizes and per-file measured extents
and counts with the source measurements; a mismatch exits non-zero and removes the zip.

## Parity

**What is identical to the old path.** Query answers from the tool and from Prometheus
2.54.1 over the old path's TSDB: the same series label sets, timestamps and float64 bit
patterns (NaN equals NaN), for the planner's query shapes. The recording path depends on
the same three inputs, all reproduced: the engine version (v0.54.1), the lookback, and
the sample set (including the later-wins duplicate rule and timestamp truncation that
matches `promtool`'s OpenMetrics parser).

The tool's own tests compare its answers with `promql`'s in-memory test storage over the
same synthetic samples, exercising every expression class the planner sends, including
counter resets, chunk-edge duplicates, a duplicate timestamp within one file, and sliced
versus unsliced evaluation byte for byte.

**Known differences, all inherited from or bounded by the old path:**

- **Lookback and series ends.** No staleness markers are reconstructed; a series that
  ended lingers for up to the lookback, as on the old path.
- **Auto-lookback** is the converter's rule pooled over all files (including gaps
  spanning chunk boundaries); the check asserts equality with the old server's flag. An
  explicit `--lookback` below 2× the slowest measured family interval prints a warning.
- **Conflicts and labels are surfaced, not silent.** Default policies stay the
  converter's: later sample wins for duplicate timestamps (within a file and across
  chunks), duplicate JSON label keys keep the last value, and label sets that differ only
  by empty-valued labels collide after empty labels are dropped like Prometheus. The
  measuring pass reports totals and up to 5 examples per class (duplicate timestamps
  identical vs conflicting, out-of-order samples, duplicate label sets, cross-chunk
  identical/conflicting overlaps, duplicate JSON keys, label collisions, invalid UTF-8
  normalization, malformed series, sub-millisecond timestamps, zero-sample groups,
  samples before a file-name start). A series with more than 65535 samples in one file is
  split across several XOR chunks, not refused.
- **Content checks at startup and empty exports.** The startup measuring pass runs the
  converter's file-level content checks on every file, drains each member to EOF (trailing
  bytes and zip CRC included), reports every ignored member with its size and reason,
  refuses chunk-like names with case variants or extra suffixes, and refuses a malformed
  file at startup, naming it, as the converter refuses it at load time. An export in which
  no chunk has any sample is refused at startup, as the converter refuses it, with
  `self-check: no metric in the export has any sample`: the measuring pass has already read
  every file once and the startup self-check then exits after finding no sample.
  `--preflight` reports whether any sample exists (`samples: none` when none does).
- **Engine version is pinned.** Prometheus 3 engines differ at range-window boundaries
  (left-open ranges); parity is against 2.54.1 only.
- **Permissive-only differences from the 2.54.1 server:** no global cap on concurrent
  queries; the 2-minute timeout and 50,000,000 sample limit apply per slice of a range
  query; 404 bodies are JSON rather than plain text.
- **Native histograms** are refused, as the converter refuses them.
- **Capture output's byte stability.** The capacity planner's `capture` itself is not
  byte-stable across runs: `internal/collector/replica_metrics.go` iterates a Go map to
  build per-replica metrics, and `internal/collector/pod_collapse.go` sums in that order,
  so last-bit float sums vary run to run. Capture comparisons are therefore numeric-noise
  comparisons, the same kind and size as the planner's own run-to-run differences.

## Alternatives considered

- **The old path (converter → promtool → local Prometheus).** Kept as the alternative. It
  is proven, but needs a converter step, a large OpenMetrics intermediate, a backfill
  proportional to the window and a Prometheus binary, and pins only `promtool`.
- **Reading the export inside the capacity planner** (`capture --from-export DIR`),
  behind `Options.Prometheus`. It avoids a process and a port, and needs no HTTP layer,
  but adds the Prometheus module to the planner's `go.mod` and thread the export loader
  through the planner. The planner does not depend on that module today. The standalone
  tool needs no planner change and its HTTP JSON is the same format the planner already
  parses.
- **Loading the export into an in-memory or temporary TSDB.** Simple with `tsdb.Open` and
  an appender, but ingest cost and memory grow with the window (a day-long export is
  large), and it needs a temporary directory. One streaming index pass that keeps only
  per-file numbers, plus reading only the chunks each query selects, bounds memory by the
  file count, slice and cache.
- **Evaluating the planner's PromQL subset directly.** A second PromQL implementation
  would drift at the edges (extrapolation at series ends, range boundaries, NaN and
  empty-set rules, `or` label handling), and every new planner query would need work on
  it. Using the upstream engine keeps the semantics.
- **Serving files without evaluating PromQL.** An answer cannot be looked up by file:
  each query is an expression over several series with rates and joins. Precomputing
  answers for a fixed set of expressions would only work for one planner version.

## Risks

- **Engine version drift.** The module pins `github.com/prometheus/prometheus v0.54.1`.
  A future change to the pin must re-run the parity check; Prometheus 3 differs at range
  boundaries.
- **Lookback mismatch.** If the tool's lookback differs from the old server's, values
  between scrapes and phantom-series durations differ. `--lookback` can be given
  explicitly; the check asserts the auto value equals the old server's flag.
- **Startup measuring-pass cost.** The startup pass reads and parses every metric file
  once before the listener opens, so startup time is proportional to export size (and
  parsing every sample costs more than a header-only scan); it also builds compact chunks
  for the bounded cross-chunk overlap window, and the self-check decodes the first and
  last chunk of every metric group. Only per-file numbers plus the bounded overlap window
  are retained and scans are bounded by `--max-decodes`, so memory stays bounded. This
  buys chunk pruning by measured sample extents (no inference from file names), startup
  refusal of malformed files naming the file, and visible conflict/duplicate reports.
  `pack` also verifies its output with one extra index pass over the zip.
- **Memory on large windows.** Defaults bound the decode path (compact chunks, streaming
  parse, singleflight, bounded concurrent decodes, runtime soft limit), but the soft
  limit is a GC target, not a hard cap; a window or cache setting too large for the
  machine can still exhaust virtual memory. The flags and their defaults are documented.
- **Maintenance of a parser.** The export JSON is read by a hand-written streaming parser
  rather than `encoding/json` so a member is never buffered whole. Tests compare it with
  a whole-buffer parser on synthetic documents and error cases.
- **The zip format is not stream-seekable.** `.tgz` archives are refused and must be
  extracted or repacked; the error says so.
- **CI cost of the parity check.** `hack/check-export-prom.sh` runs inside
  `lint-deploy-scripts` (kept there for now): each run adds a cold build of the nested
  module (including the Prometheus dependency graph), its vet and tests, and three local
  servers. The Prometheus release tarball is the same one the existing promtool checks
  already download. It can later move to an optional target or a smaller CI test if the
  job's cost becomes a problem.

**Upgrading the pinned engine.** Changing the `github.com/prometheus/prometheus` pin needs
this checklist:

- re-run `hack/check-export-prom.sh` against the matching `promtool` and `prometheus`
  release (set `PROMTOOL_VERSION` to that release first);
- re-verify the auto-lookback rule still equals `hack/promjson-to-openmetrics.py`'s rule;
- re-check the `promql.EngineOpts` in `query.go` against that release's
  `cmd/prometheus/main.go` server defaults;
- re-check the HTTP parameter and error mapping in `api.go` against that release's
  `web/api/v1`.

## Test plan

- **Unit tests (synthetic data only).** Answer parity against `promql` test storage over
  the expression classes above; chunk-edge and within-file duplicate deduplication;
  counter resets inside and across chunks; sliced versus unsliced encoding equality and
  `@ start()`/`@ end()` not sliced; missing chunk refusal and `--allow-missing-chunks`
  with uncovered time ranges; stray `.json` names; ignored members reported; chunk-like
  case/extra-suffix names refused; trailing bytes, truncation and zip CRC refused at
  startup naming the file; malformed files refused at startup naming the file; uneven,
  overlapping and out-of-range chunk starts, samples before a file-name start, empty
  files, series split across multiple XOR chunks, and zero-sample series; within-file
  duplicate timestamps identical/conflicting, out-of-order samples, duplicate label sets,
  cross-chunk identical/conflicting overlaps, duplicate JSON label keys, empty-valued
  label collisions, invalid UTF-8 replacement, malformed series, sub-millisecond
  timestamps and pooled gap/chunk-deviation reports; lookback warning below 2×;
  zip (deflate and zstd) parity with a directory; archive refusals; `pack` kept and
  skipped files named, skipped `.json`/chunk-like refusal, output re-index verification
  and zip removal on mismatch, and its level mapping; byte-bounded LRU accounting,
  eviction while iterating, singleflight, bounded concurrent decodes, iterator clipping
  and cross-chunk deduplication, streaming-parser boundaries and errors; lookback rule
  (median half-to-even, slowest-family tie-break, pooled all files incl. boundary gaps);
  self-check every group's first/last chunk and later-wins conflicts; HTTP shape,
  parameter errors, absent-metric warnings, query log, banner, preflight and
  missing-metric report.
- **Synthetic parity check (`hack/check-export-prom.sh`).** A synthetic export fixture
  under `hack/testdata/export-prom/` goes through both paths: the converter, `promtool`
  and a Prometheus 2.54.1 server versus `export-prom` on the directory and on a packed
  zip. The check asserts the tool's printed lookback equals the old server's flag, runs
  the planner's query shapes against both servers and compares parsed JSON (labels,
  timestamps, float64 bits, NaN = NaN), checks the packed zip answers identically,
  compares an uneven-chunk-start fixture against the old path, and covers the new
  refusals (trailing data, chunk-like names, skipped `.json` in pack). It also builds,
  vets and tests the nested module.
