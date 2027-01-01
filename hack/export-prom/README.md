# export-prom

An optional standalone HTTP server that answers the Prometheus HTTP query API
(instant and range queries) directly from a planner-export folder: one JSON file per
metric per time chunk, holding raw samples. It embeds the upstream PromQL engine from
`github.com/prometheus/prometheus v0.54.1` — the same engine version as the Prometheus
2.54.1 server used by the documented load path — behind a file-backed
`storage.Queryable`, with no TSDB, no conversion and no `promtool` step.

The capacity planner (CP) is unchanged: `capacity-planner capture --prometheus
http://127.0.0.1:PORT` reads from export-prom as it reads from any Prometheus, and
produces the same recording as the converter → `promtool tsdb create-blocks-from
openmetrics` → local Prometheus 2.54.1 path with `--query.lookback-delta`. The
[record-for-capacity-planner guide](../../docs/guides/record-for-capacity-planner/)
documents both paths; the converter path stays the alternative.

The design and its parity limits are described in
[the proposal](../../docs/proposals/export-prom.md).

## Build and test

This directory is its own Go module. From here:

```
go build -o ../../bin/export-prom .
go vet ./...
go test ./...
```

`make export-prom` builds `bin/export-prom` from the repository root. `make
test-export-prom` runs this module's vet and tests, and `hack/check-export-prom.sh`
runs the synthetic parity check against the old path.

The tests use synthetic data generated in the test code only. `TestVerifyPackedArchive` is
opt-in: set `EXPORT_PROM_VERIFY_ZIP` and `EXPORT_PROM_VERIFY_SOURCE` to verify a packed
archive against its source (bytes and CRC32).

## Run the server

```
export-prom --dir <planner-export directory | planner-export.zip> \
            [--listen 127.0.0.1:9092] [--listen-any] \
            [--lookback 240s] [--slice 1h] \
            [--cache-mb 256] [--max-decodes 4] [--mem-limit-mb 2560] \
            [--allow-missing-chunks] [--log-queries FILE] [--preflight]
```

| Flag | Meaning |
|---|---|
| `--dir` | Planner export: a directory or a `.zip` archive (required). |
| `--listen` | Listen address; default `127.0.0.1:9092`. Non-loopback addresses are refused unless `--listen-any` is given. |
| `--lookback` | Engine lookback delta. Omitted: computed by the converter's rule (4 × round(median scrape interval) of the slowest family) from the pooled gap histogram measured over all files at startup, and printed at startup with the per-family measured intervals. Given: startup warns (does not refuse) when it is below 2× the slowest measured family interval. |
| `--slice` | `query_range` slice length (default `1h`; `0` disables slicing). A range query whose expression uses `@ start()` or `@ end()` is never sliced. |
| `--cache-mb` | Bound on the decoded-chunk LRU in MB of real accounted bytes: XOR chunk bytes, series metadata, interned label sets and overhead (default `256`; `0` disables caching). |
| `--max-decodes` | Maximum concurrent chunk decodes and startup measuring-pass file scans (default `4`; at least `1`). Concurrent requests for the same chunk are coalesced by singleflight. |
| `--mem-limit-mb` | Go runtime soft memory limit in MB, applied with `debug.SetMemoryLimit` at startup (default `2560`; `0` disables). If `GOMEMLIMIT` is set in the environment, it takes precedence and the flag is ignored. The applied setting is printed at startup. |
| `--allow-missing-chunks` | Log each missing chunk and its uncovered measured time range instead of refusing to start. |
| `--log-queries FILE` | Append every query request as one JSON line (`endpoint`, `query`, `start`, `end`, `step`, `time`). |
| `--preflight` | Explicit opt-in scan: re-read every file for distinct label sets and print metric names, chunk count and measured coverage, series count, sample presence, then exit. |

The server fails fast before listening if the startup self-check fails:
(1) an instant query on one sample of a counter returns exactly the stored value
(labels and float64 bits), (2) `rate(<counter>[5m])` over a 10-minute window returns finite
values, (3) `histogram_quantile` over a `_bucket` metric succeeds when the export has one,
and (4) the stored-value check runs on every metric group, on the group's first and last
chunk by measured extents (minT and maxT). Later-wins conflicts are accepted (the check
verifies against the merged stored value). Any failure prints the reason and exits
non-zero. After the self-check the startup banner lists the served endpoints
(`/api/v1/query`, `/api/v1/query_range`) and the measured counts: metrics, files, chunks,
series, samples and coverage.

On SIGINT/SIGTERM the server shuts down and prints the metric names that queries asked for
and the export does not have.

### CP command line

Keys in `window.txt` are read as data, never sourced:

```
E=<export dir>
while IFS='=' read -r k v; do
  case "$k" in NAMESPACE|CAPTURE_FROM|TO|ENGINE|DECODE_ARGS|PREFILL_ARGS) printf -v "$k" '%s' "$v";; esac
done < "$E/window.txt"
capacity-planner capture --prometheus http://127.0.0.1:9092 --namespace "$NAMESPACE" \
  --kube-state-metrics --from "$CAPTURE_FROM" --to "$TO" --engine "$ENGINE" \
  --engine-args "$DECODE_ARGS" --prefill-engine-args "$PREFILL_ARGS" \
  -o <out>.capture.jsonl.gz
```

Pass `--policy planner-export/policy.yaml` when the export holds the model's scaling policy.

## Data sources

- A directory, or a `.zip` archive read on demand (`archive/zip.NewReader` over
  `io.ReaderAt`; `File.Open` per member; members may be read concurrently). Members may sit
  at the archive root or under one top-level folder such as `planner-export/`; all `.json`
  members must be at the same level. `._*` files and non-`.json` files are ignored and
  every ignored member is reported with its name, size and reason at startup. A member
  whose name looks like a metric chunk file case-insensitively or with an extra suffix
  (for example `METRIC.123.JSON`, `METRIC.123.json.gz`) is refused at startup rather than
  silently ignored.
- `.tar`, `.tgz` and `.tar.gz` are refused with an explanation: they have no index and are
  not seekable (reading one member means reading every byte before it). Extract one or
  repack it as a `.zip` with `export-prom pack`.
- zstd-compressed zip members are supported: `klauspost/compress/zstd` (`v1.17.9`, already
  in the Prometheus module graph) registers its decompressor for WinZip method 93 and
  PKWARE method 20 on the zip reader. Deflate members use the standard library. The
  `exportSource` interface is the seam for another seekable archive format.

## Startup measuring pass and query reads

At startup, before it listens, the server runs one measuring pass over the export:

- **Measuring pass**: list the members and parse each `.json` basename as
  `METRIC.CHUNKSTART.json` (with `:` written as `_` in file names; the JSON `__name__` is
  always used for the metric name), apply the converter's chunk-set check (a missing chunk
  refuses startup unless `--allow-missing-chunks`, which prints each missing chunk's
  uncovered measured time range), then read every metric file once, streaming, at most
  `--max-decodes` files at a time. Every member is drained to EOF requiring only
  whitespace, so trailing bytes and zip member CRCs are checked. For each file the pass
  records its measured minimum and maximum sample timestamp over all series, series count
  and sample count; it builds the per-series gap histogram and pools it over ALL files
  (including gaps spanning chunk boundaries) exactly like the converter's lookback rule,
  computes the per-family median intervals, and reports any chunk whose own median differs
  from the pooled one by more than 2×. It runs the converter's file-level content checks on
  every file — status `success`, resultType `matrix`, a `__name__` on every series, no
  native histograms, and naming agreement between a file's `__name__` and its metric group
  — and refuses startup naming the file on the first failure. Only per-file numbers and a
  bounded sliding window of compact chunks (for cross-chunk overlap detection) are kept.
  A progress line is printed to stderr, and the startup log reports the total time and
  file count (`indexed N metrics from M files (K chunks) in T`). The pass costs time
  proportional to the export size, because every file is read and parsed once before the
  server accepts queries.
- **Surfaced conflicts and counts**: the pass counts and reports at startup, with totals
  and up to 5 examples each: within-file duplicate timestamps (identical values vs
  conflicting float64 bits), out-of-order samples, duplicate label sets within a file,
  cross-chunk overlapping samples (identical edge samples counted only; conflicting values
  reported with both files/values), duplicate JSON label keys (last key wins), label
  collisions after dropping empty-valued labels, invalid UTF-8 label strings (normalized
  with Python's `errors="replace"` semantics), malformed series (missing `values` or using
  `value`), sub-millisecond timestamps, metric groups with zero samples, and files whose
  first sample is earlier than the file-name start. Default answer policies are the
  converter's (later sample wins for duplicates), now visible rather than silent.
- **Queries**: only the chunks whose measured sample range `[min, max]` overlaps what a
  selector needs are decoded (through the LRU cache). A file with no samples is never
  selected. Chunk selection never infers a chunk's extent from its file name, so uneven
  or overlapping chunk starts and samples outside a file's nominal start are served. A
  series with more than 65535 samples in one file is split across several XOR chunks
  rather than refused. A selector whose `__name__` matches no indexed metric adds a JSON
  `warnings` entry to the query response. Range queries using `@ start()`/`@ end()` are
  not sliced.
- **Lookback**: when `--lookback` is omitted, the converter's rule (4 × round(median) of
  the slowest family's pooled intra-series gaps measured over all files) is printed at
  startup along with the per-family intervals. An explicit `--lookback` below 2× the
  slowest measured family interval prints a warning (never refuses).
- **Self-check**: the counter stored-value check, a 10-minute `rate`, the histogram check
  when a `_bucket` metric exists, and the stored-value check on every metric group's first
  and last chunk by measured extents (minT/maxT).
- **Content checks**: performed on every file during the startup measuring pass (see
  above); a malformed file is refused at startup, naming the file, rather than at query
  time. `--preflight` performs the same pass and then re-reads every file for distinct
  label sets and the export summary.

### Memory behavior

Chunks are held compactly and queries read them without copying samples:

- **Decoded chunk representation**: each series is stored as Prometheus
  `chunkenc.XORChunk` bytes; label sets are interned and shared across chunks so a
  label set is stored once while any cached chunk references it. The LRU charges real
  bytes (XOR bytes, series metadata, shared labels and overhead) against `--cache-mb`
  and evicts least-recently-used chunks (and unreferenced label sets) to stay within it.
- **Streaming decode**: a member is parsed incrementally from the source reader through
  a fixed-size buffer (never read whole into memory), both in the startup measuring pass
  and on query decodes. At most `--max-decodes` file scans or chunk decodes run at once,
  and concurrent requests for one chunk key share a single decode (singleflight). The
  measuring pass keeps only per-file numbers plus compact chunks currently overlapping in
  a metric group's sliding window, so its memory does not grow with the export.
- **Direct iterators and clipping**: `Select` returns series whose iterators read the
  cached XOR chunks directly, merging chunk entries in chunk order with the converter's
  dedupe rule (a duplicate timestamp keeps the later chunk, or later series entry within
  one file) and exposing only samples inside the query's `[from, to]` window. No
  per-query sample copies or `[]chunks.Sample` boxing are built.
- **Runtime memory limit**: `--mem-limit-mb` (default `2560`) sets Go's soft memory limit
  with `debug.SetMemoryLimit` unless `GOMEMLIMIT` is present in the environment; the
  startup log prints the limit in effect. It is a GC target, not a hard allocation cap.
- `pack` is the explicit conversion mode (and verifies its output with the same measuring
  pass); `--preflight` re-reads each member for label sets, streaming through the same
  parser rather than buffering whole members.

The unit tests include synthetic tests for these mechanisms (singleflight, bounded
decode concurrency, clipping, cross-chunk dedupe through iterators, LRU byte accounting,
and streaming-parser errors/buffer boundaries).

## pack

```
export-prom pack --in <dir | .tgz | .tar.gz | .tar> --out <file.zip> \
                 [--method zstd|deflate] [--level ...] [--workers N] [--force]
```

`pack` streams the input once (a `.tgz`/`.tar` is read sequentially; this is the explicit
one-time conversion) and writes only the export's files under `planner-export/` inside a
zip: metric chunk files named `METRIC.CHUNKSTART.json` (including the guide's
`<metric>-own` controller variants) plus `window.txt`, `window.export.txt`,
`epp-config.yaml`, `restarts.txt` and `policy.yaml`; `._*` and all other files are
skipped and every skipped file is named on stderr with its size and reason. A skipped
file that ends in `.json` (case-insensitive) or looks like a metric chunk (for example a
metric name containing a dot, `.JSON` or an extra suffix) is refused: exit non-zero, name
the file, and leave no output zip behind, so pack cannot silently drop data. An existing
`--out` is refused unless `--force` is given. `pack` also refuses an input in which no
metric chunk file is kept (exit non-zero, naming the input, with no output zip left
behind), for example its parent folder: a directory input is not searched recursively.
After writing the zip, `pack` re-opens it and runs the same measuring/index pass over it,
comparing file count, sizes and per-file measured extents and counts with the source
measurements; a mismatch exits non-zero and removes the zip. It prints the counts of
packed and skipped files, input and output sizes, method/level and time.

- Default: `--method zstd`, best klauspost level (`SpeedBestCompression`). klauspost
  `v1.17.9` level names and their documented zstd equivalents: `fastest` (fastest mode),
  `default` (roughly zstd level 3), `better` (roughly zstd level 7–8), `best` (best
  available compression). A number is also accepted and mapped with
  `EncoderLevelFromZstd`: `<3` fastest, `3–5` default, `6–9` better, `>=10` best.
- `deflate`: `--level` is a standard flate level in `-2..9` (default: flate default).
- Members are compressed in parallel (`--workers`, default `min(GOMAXPROCS, 4)`) with each
  worker compressing independently and `zip.Writer.CreateRaw` writing the results in
  order, so memory is bounded by the number of workers times a member's raw and compressed
  size.

`pack` stores each member with the CRC32 of its source bytes. `TestVerifyPackedArchive`
(env-gated) verifies a packed archive against its source: same kept member set, equal bytes
and equal CRC32.

## Endpoints

- `/api/v1/query` and `/api/v1/query_range`, GET and POST form.
- Parameters, limits and error codes follow Prometheus 2.54.1: `start`/`end`/`step`/`time`,
  `timeout`, `lookback_delta`, `end < start`, `step <= 0`, the 11,000-point limit;
  `bad_data` 400, `execution` 422, `timeout` 503, `internal` 500, `canceled` 499.
- Responses are the Prometheus JSON format (`status`, `data.resultType`, `data.result`,
  `warnings`/`infos` when present, `errorType`/`error` on failure); values are encoded as
  `NaN`, `+Inf`, `-Inf` strings exactly as Prometheus does. A selector whose `__name__`
  matches no indexed metric adds an `export-prom: selector matches no indexed metric: ...`
  warning.
- The supported endpoints `/api/v1/query` and `/api/v1/query_range` are listed in the
  startup banner. Every other path answers 404 with a Prometheus-style JSON error body and
  logs the path to stderr.
- CP's capture path only calls `query_range` on the HTTP API (its instant `Query` calls go
  through the CP wrapper to range queries); `/api/v1/query` is provided as well.

## Security

`--listen-any` binds a non-loopback address with no authentication, TLS or rate limiting;
use it only on trusted networks, and prefer keeping the default loopback listener reached
through an SSH tunnel. Export member names are limited to one directory level and path
traversal is refused, but there is no limit on total uncompressed size or member count,
so inspect exports from untrusted sources first (as the guide advises for
`planner-export.tgz`).

## Limits and known differences from the old path

- **Engine version pinned**: `github.com/prometheus/prometheus v0.54.1`, the Prometheus
  2.54.1 engine. Prometheus 3 engines differ at range-window boundaries (left-open ranges);
  parity is against 2.54.1 only.
- **Lookback and series ends**: what the lookback is: how far before an evaluation time a
  plain selector may take a series' latest sample (so 60 s scrapes carry across 15 s steps,
  and a series that ended lingers up to the lookback). The old path sets it on the server
  (`--query.lookback-delta`); export-prom must use the same value or capture values between
  scrapes and phantom-series durations differ. It reproduces the old path and does
  not reconstruct staleness markers.
- **Auto-lookback is measured over all files** with the converter's rule (4 ×
  round(median) of the slowest metric family's intra-series gaps pooled over all files,
  including gaps spanning chunk boundaries). The synthetic parity check asserts the
  printed lookback equals the old server's flag before comparing. An explicit
  `--lookback` below 2× the slowest measured family interval prints a warning.
- **Conflicts are surfaced, not silently resolved differently from the converter**: the
  default policy stays the converter's (later sample wins for duplicate timestamps,
  within a file and across chunks; duplicate JSON label keys keep the last; label sets
  differing only by empty-valued labels collide after empty labels are dropped like
  Prometheus). The measuring pass prints totals and up to 5 examples per class at startup.
- **An export with no sample at all is refused at startup**, as the converter refuses it:
  the startup measuring pass reads every file once and the startup self-check then exits
  with `self-check: no metric in the export has any sample`. `--preflight` reports whether
  any sample exists (`samples: none` when none does).
- **Range queries are sliced**: each `--slice` piece is evaluated as its own range query,
  so `@ start` and `@ end` refer to that slice's bounds rather than the whole query's,
  except that a query whose expression uses `@ start()` or `@ end()` is not sliced at all.
  Pass `--slice 0` for single-query semantics. (The planner sends no `@`.)
- **Permissive-only divergences from the 2.54.1 server**: no `ActiveQueryTracker`, so no
  default 20-concurrent-query cap; the 2-minute timeout and 50,000,000 max-samples apply
  per slice of a `query_range`.
- 404 bodies are JSON, not the server's plain-text `404 page not found`.
- Native histograms are refused.
- The capacity planner's `capture` is not byte-stable across runs of its own: it sums
  per-replica metrics in the iteration order of a Go map. Capture comparisons between
  export-prom and the old path are numeric-noise comparisons, the same kind and size as
  the planner's run-to-run differences.

## Synthetic parity check

`hack/check-export-prom.sh` (make `check-export-prom`) builds this module, runs its vet and
test suite, then compares export-prom with the old path on synthetic fixtures under
`hack/testdata/export-prom/`: it converts and backfills them with the converter and
`promtool`, serves the blocks with Prometheus 2.54.1, starts export-prom on the fixture
directory and on a packed zip, asserts the printed lookback equals the old server's flag,
replays the planner's query shapes against both servers, compares parsed JSON (series label
sets, timestamps, float64 bit patterns, NaN = NaN), and checks the refusals.
