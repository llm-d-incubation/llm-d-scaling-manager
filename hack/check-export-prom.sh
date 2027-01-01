#!/usr/bin/env bash
# Runs the optional export-prom tool (hack/export-prom/) against the manual
# recording load path on synthetic fixtures: builds, vets and tests the nested
# module, then converts and backfills the fixtures with
# hack/promjson-to-openmetrics.py and promtool, serves the blocks with
# Prometheus 2.54.1 (the old path), serves the fixture directory and a packed
# zip with export-prom, asserts the tool's printed lookback equals the old
# server's --query.lookback-delta, and compares the parsed JSON answers of the
# planner's query shapes (series label sets, timestamps, float64 bit patterns,
# NaN = NaN). Also checks pack keeps the files an export needs and that broken
# exports are refused as the converter refuses them.
#
# PROMTOOL is the promtool binary and PROMETHEUS the Prometheus server binary
# (make promtool prometheus installs pinned 2.54.1 ones).
set -u

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
MODULE="$ROOT/hack/export-prom"
FIX="$ROOT/hack/testdata/export-prom/planner-export"
CONVERT="$ROOT/hack/promjson-to-openmetrics.py"
PROMTOOL=${PROMTOOL:-promtool}
PROMETHEUS=${PROMETHEUS:-prometheus}
TMP=$(mktemp -d)
OLD_PID=
DIR_PID=
ZIP_PID=
UNEVEN_OLD_PID=
UNEVEN_DIR_PID=
cleanup() {
  local pid
  for pid in "$OLD_PID" "$DIR_PID" "$ZIP_PID" "$UNEVEN_OLD_PID" "$UNEVEN_DIR_PID"; do
    if [ -n "$pid" ]; then kill "$pid" 2>/dev/null; fi
  done
  for pid in "$OLD_PID" "$DIR_PID" "$ZIP_PID" "$UNEVEN_OLD_PID" "$UNEVEN_DIR_PID"; do
    if [ -n "$pid" ]; then wait "$pid" 2>/dev/null; fi
  done
  rm -rf "$TMP"
}
trap cleanup EXIT
fail=0

START=1700000000
END=1700000240
STEP=15

freeport() {
  python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

wait_http() { # wait_http URL PID LOG [curl-flags...]
  # Pass -f when the endpoint answers 2xx once ready (Prometheus /-/ready, which
  # returns 503 while loading); export-prom's / answers 404 by design.
  local url=$1 pid=$2 log=$3
  shift 3
  local _
  for _ in $(seq 1 100); do
    if curl -s -o /dev/null "$@" "$url" 2>/dev/null; then return 0; fi
    if ! kill -0 "$pid" 2>/dev/null; then
      echo "FAIL: server exited before answering ($url):" >&2
      tail -5 "$log" >&2
      return 1
    fi
    sleep 0.2
  done
  echo "FAIL: server not ready at $url" >&2
  tail -5 "$log" >&2
  return 1
}

# 1. Build, vet and test the nested export-prom module.
if ! command -v go >/dev/null 2>&1; then
  echo "FAIL: go not found; export-prom is a Go module under hack/export-prom" >&2
  exit 1
fi
if ! ( cd "$MODULE" && go build -o "$TMP/export-prom" . ); then
  echo "FAIL: export-prom does not build" >&2
  exit 1
fi
if ! ( cd "$MODULE" && go vet ./... ); then
  echo "FAIL: go vet failed for hack/export-prom" >&2
  fail=1
fi
if ! ( cd "$MODULE" && go test -count=1 ./... ); then
  echo "FAIL: go test failed for hack/export-prom" >&2
  fail=1
fi

# 2. Preflight over the fixture export.
preflight=$("$TMP/export-prom" --dir "$FIX" --preflight 2>"$TMP/preflight.err") || {
  echo "FAIL: preflight refused the fixture export: $(cat "$TMP/preflight.err")" >&2
  fail=1
}
echo "$preflight" | grep -q "^  kube_pod_labels$" || {
  echo "FAIL: preflight output does not list kube_pod_labels" >&2
  fail=1
}
echo "$preflight" | grep -q "^samples: present$" || {
  echo "FAIL: preflight output does not report samples present" >&2
  fail=1
}

# 3. The old load path: converter, promtool backfill, Prometheus 2.54.1.
if ! python3 "$CONVERT" -o "$TMP/planner-export.om" "$FIX"/*.json 2>"$TMP/convert.err"; then
  echo "FAIL: the converter refused the fixture export: $(cat "$TMP/convert.err")" >&2
  fail=1
fi
want_lookback=$(sed -n 's/.*--query.lookback-delta=\([0-9][0-9]*\)s.*/\1/p' "$TMP/convert.err" | tail -1)
if [ -z "$want_lookback" ]; then
  echo "FAIL: the converter did not print a lookback: $(cat "$TMP/convert.err")" >&2
  fail=1
fi
if ! command -v "$PROMTOOL" >/dev/null 2>&1; then
  echo "FAIL: promtool not found (PROMTOOL=$PROMTOOL); run make promtool" >&2
  exit 1
fi
if ! command -v "$PROMETHEUS" >/dev/null 2>&1; then
  echo "FAIL: prometheus not found (PROMETHEUS=$PROMETHEUS); run make prometheus" >&2
  exit 1
fi
if [ "$fail" -eq 0 ]; then
  if ! "$PROMTOOL" tsdb create-blocks-from openmetrics "$TMP/planner-export.om" "$TMP/tsdb" >"$TMP/backfill.log" 2>&1; then
    echo "FAIL: promtool refused the converter's output:" >&2
    cat "$TMP/backfill.log" >&2
    fail=1
  fi
fi

: > "$TMP/empty.yml"
OLD_PORT=$(freeport)
if [ "$fail" -eq 0 ]; then
  "$PROMETHEUS" --config.file="$TMP/empty.yml" --storage.tsdb.path="$TMP/tsdb" \
    --storage.tsdb.retention.time=10y --query.lookback-delta="${want_lookback}s" \
    --web.listen-address="127.0.0.1:$OLD_PORT" >"$TMP/prometheus.log" 2>&1 &
  OLD_PID=$!
  wait_http "http://127.0.0.1:$OLD_PORT/-/ready" "$OLD_PID" "$TMP/prometheus.log" -f || fail=1
fi

# 4. export-prom on the fixture directory, without --lookback: its printed
# lookback must equal the old server's flag before answers are compared.
DIR_PORT=$(freeport)
if [ "$fail" -eq 0 ]; then
  "$TMP/export-prom" --dir "$FIX" --listen "127.0.0.1:$DIR_PORT" \
    --log-queries "$TMP/queries.jsonl" >"$TMP/export-prom-dir.log" 2>&1 &
  DIR_PID=$!
  wait_http "http://127.0.0.1:$DIR_PORT/" "$DIR_PID" "$TMP/export-prom-dir.log" || fail=1
  got_lookback=$(sed -n 's/^export-prom: lookback \([0-9][0-9]*\)s$/\1/p' "$TMP/export-prom-dir.log" | tail -1)
  if [ "$got_lookback" != "$want_lookback" ]; then
    echo "FAIL: export-prom printed lookback [${got_lookback:-none}]s, the converter's is ${want_lookback:-none}s" >&2
    fail=1
  fi
  if ! grep -q "^export-prom: endpoints: /api/v1/query, /api/v1/query_range$" "$TMP/export-prom-dir.log"; then
    echo "FAIL: startup banner does not list the supported endpoints" >&2
    fail=1
  fi
  if ! grep -qE "^export-prom: cross-chunk overlapping samples \(conflicting values\): [1-9]" "$TMP/export-prom-dir.log"; then
    echo "FAIL: startup summary does not report the fixture's cross-chunk conflict count" >&2
    fail=1
  fi
  if ! grep -q "^export-prom: ignored members (.*):$" "$TMP/export-prom-dir.log" || ! grep -q "README.txt" "$TMP/export-prom-dir.log"; then
    echo "FAIL: startup summary does not report the ignored README.txt member" >&2
    fail=1
  fi
fi

# 5. Pack the fixture export and assert what the zip holds.
ZIP="$TMP/planner-export.zip"
if ! "$TMP/export-prom" pack --in "$FIX" --out "$ZIP" >"$TMP/pack.log" 2>&1; then
  echo "FAIL: export-prom pack failed: $(cat "$TMP/pack.log")" >&2
  fail=1
elif ! grep -q "skipped README.txt .*not an export file" "$TMP/pack.log"; then
  echo "FAIL: pack did not name the skipped README.txt: $(cat "$TMP/pack.log")" >&2
  fail=1
elif ! python3 -I - "$ZIP" "$FIX" <<'PY'
import os, sys, zipfile
zip_path, fix = sys.argv[1], sys.argv[2]
kept = sorted(n for n in os.listdir(fix)
              if n != "README.txt" and not n.startswith("._"))
got = sorted(n[len("planner-export/"):] for n in zipfile.ZipFile(zip_path).namelist()
             if not n.endswith("/"))
if got != kept:
    print(f"FAIL: packed members {got} != export files {kept}", file=sys.stderr)
    sys.exit(1)
for need in ("window.txt", "policy.yaml", "epp-config.yaml", "restarts.txt"):
    if need not in got:
        print(f"FAIL: pack skipped {need}", file=sys.stderr)
        sys.exit(1)
if "README.txt" in got:
    print("FAIL: pack kept README.txt", file=sys.stderr)
    sys.exit(1)
PY
then
  fail=1
fi

# 6. export-prom on the packed zip.
ZIP_PORT=$(freeport)
if [ "$fail" -eq 0 ]; then
  "$TMP/export-prom" --dir "$ZIP" --listen "127.0.0.1:$ZIP_PORT" >"$TMP/export-prom-zip.log" 2>&1 &
  ZIP_PID=$!
  wait_http "http://127.0.0.1:$ZIP_PORT/" "$ZIP_PID" "$TMP/export-prom-zip.log" || fail=1
fi

# 7. Compare query answers: old path vs export-prom directory, and the
# directory vs the packed zip, for the planner's query shapes.
cat > "$TMP/compare.py" <<'PY'
import json, math, struct, sys

def norm(doc):
    if doc.get("status") != "success":
        return ("error", doc.get("errorType"), doc.get("error"), {})
    data = doc.get("data") or {}
    series = {}
    for s in data.get("result") or []:
        key = tuple(sorted((s.get("metric") or {}).items()))
        if "values" in s:
            vals = s["values"]
        elif "value" in s:
            vals = [s["value"]]
        else:
            vals = []
        series[key] = vals
    return (data.get("resultType"), "", "", series)

def val_eq(a, b):
    if a == b:
        return True
    try:
        fa, fb = float(a), float(b)
    except (TypeError, ValueError):
        return False
    if math.isnan(fa) or math.isnan(fb):
        return math.isnan(fa) and math.isnan(fb)
    return struct.pack(">d", fa) == struct.pack(">d", fb)

def compare(label, a_path, b_path):
    with open(a_path, encoding="utf-8") as f:
        a = norm(json.load(f))
    with open(b_path, encoding="utf-8") as f:
        b = norm(json.load(f))
    if a[0] != b[0]:
        return f"{label}: resultType {a[0]} != {b[0]}"
    if a[0] == "error":
        return None if a[1:3] == b[1:3] else f"{label}: error {a[1:3]} != {b[1:3]}"
    sa, sb = a[3], b[3]
    if set(sa) != set(sb):
        only_a = sorted(set(sa) - set(sb))[:2]
        only_b = sorted(set(sb) - set(sa))[:2]
        return f"{label}: series differ; only A {only_a}, only B {only_b}"
    for key in sa:
        va, vb = sa[key], sb[key]
        if len(va) != len(vb):
            return f"{label}: series {dict(key)} has {len(va)} points vs {len(vb)}"
        for (ta, xa), (tb, xb) in zip(va, vb):
            if float(ta) != float(tb):
                return f"{label}: series {dict(key)} timestamp {ta} vs {tb}"
            if not val_eq(xa, xb):
                return f"{label}: series {dict(key)} at {ta}: value {xa!r} vs {xb!r}"
    return None

# compare.py LABEL FILE_A FILE_B ...: every file after A must equal A.
label = sys.argv[1]
base = sys.argv[2]
for other in sys.argv[3:]:
    diff = compare(label, base, other)
    if diff:
        print(diff, file=sys.stderr)
        sys.exit(1)
sys.exit(0)
PY

fetch_range() { # fetch_range PORT QUERY OUT
  curl -sS -G "http://127.0.0.1:$1/api/v1/query_range" \
    --data-urlencode "query=$2" --data-urlencode "start=$START" \
    --data-urlencode "end=$END" --data-urlencode "step=${STEP}s" -o "$3"
}
fetch_instant() { # fetch_instant PORT QUERY TIME OUT
  curl -sS -G "http://127.0.0.1:$1/api/v1/query" \
    --data-urlencode "query=$2" --data-urlencode "time=$3" -o "$4"
}

QUERIES=(
  'sum by (pod) (rate(vllm:prompt_tokens_by_source_total[5m]))'
  'sum by (pod) (increase(vllm:prompt_tokens_by_source_total[1m]))'
  'avg by (pod) (max_over_time(vllm:kv_cache_usage_perc[1m]))'
  'min by (pod) (min_over_time(vllm:kv_cache_usage_perc[1m]))'
  'vllm:kv_cache_usage_perc'
  'histogram_quantile(0.95, sum by (le, pod) (rate(vllm:request_prompt_tokens_bucket[5m])))'
  'sum by (le) (rate(vllm:request_prompt_tokens_bucket[1m]))'
  'count by (pod) (kube_pod_labels)'
  'kube_pod_labels'
  'vllm:prompt_tokens_by_source_total{source="local_compute"} > 0'
  'label_replace(sum by (pod) (rate(vllm:prompt_tokens_by_source_total[1m])), "pod2", "$1", "pod", "(.*)")'
  '{__name__=~"vllm:kv_cache_usage_perc"}'
  'sum without (engine) (vllm:kv_cache_usage_perc)'
  'avg by (pod) (vllm:kv_cache_usage_perc) and on (pod) sum by (pod) (kube_pod_labels)'
  'sglang:token_usage'
  'nonexistent_metric_total'
)

total=0
identical=0
if [ "$fail" -eq 0 ]; then
  i=0
  for q in "${QUERIES[@]}"; do
    i=$((i + 1))
    total=$((total + 1))
    fetch_range "$OLD_PORT" "$q" "$TMP/old.$i.json"
    fetch_range "$DIR_PORT" "$q" "$TMP/dir.$i.json"
    fetch_range "$ZIP_PORT" "$q" "$TMP/zip.$i.json"
    if python3 -I "$TMP/compare.py" "range query [$q]" "$TMP/old.$i.json" "$TMP/dir.$i.json" "$TMP/zip.$i.json" 2>"$TMP/cmp.err"; then
      identical=$((identical + 1))
    else
      echo "FAIL: $(cat "$TMP/cmp.err")" >&2
      fail=1
    fi
  done
  total=$((total + 1))
  fetch_instant "$OLD_PORT" 'sum by (pod) (rate(vllm:prompt_tokens_by_source_total[5m]))' 1700000180 "$TMP/old.i.json"
  fetch_instant "$DIR_PORT" 'sum by (pod) (rate(vllm:prompt_tokens_by_source_total[5m]))' 1700000180 "$TMP/dir.i.json"
  fetch_instant "$ZIP_PORT" 'sum by (pod) (rate(vllm:prompt_tokens_by_source_total[5m]))' 1700000180 "$TMP/zip.i.json"
  if python3 -I "$TMP/compare.py" "instant query" "$TMP/old.i.json" "$TMP/dir.i.json" "$TMP/zip.i.json" 2>"$TMP/cmp.err"; then
    identical=$((identical + 1))
  else
    echo "FAIL: $(cat "$TMP/cmp.err")" >&2
    fail=1
  fi
fi

# 8. Uneven chunk starts: the fixture with every 120 s chunk also copied to
# 150 s (starts 0, 120, 150) must still serve a sample at 75 s with a short
# lookback, matching the old path with the same lookback. Chunk selection
# prunes by measured sample ranges, not an inferred chunk length (the smallest
# start gap, 30 s, would have pruned the chunk starting at 0 s).
if [ "$fail" -eq 0 ]; then
  uneven="$TMP/uneven"
  mkdir -p "$uneven"
  cp "$FIX"/*.json "$uneven/"
  for f in "$FIX"/*.1700000120.json; do
    base=$(basename "$f")
    cp "$f" "$uneven/${base%.1700000120.json}.1700000150.json"
  done
  if ! python3 "$CONVERT" -o "$TMP/uneven.om" "$uneven"/*.json 2>"$TMP/uneven-convert.err"; then
    echo "FAIL: the converter refused the uneven-starts export: $(cat "$TMP/uneven-convert.err")" >&2
    fail=1
  elif ! "$PROMTOOL" tsdb create-blocks-from openmetrics "$TMP/uneven.om" "$TMP/tsdb-uneven" >"$TMP/uneven-backfill.log" 2>&1; then
    echo "FAIL: promtool refused the uneven-starts converter output:" >&2
    cat "$TMP/uneven-backfill.log" >&2
    fail=1
  fi
fi
UNEVEN_OLD_PORT=$(freeport)
UNEVEN_DIR_PORT=$(freeport)
if [ "$fail" -eq 0 ]; then
  "$PROMETHEUS" --config.file="$TMP/empty.yml" --storage.tsdb.path="$TMP/tsdb-uneven" \
    --storage.tsdb.retention.time=10y --query.lookback-delta=20s \
    --web.listen-address="127.0.0.1:$UNEVEN_OLD_PORT" >"$TMP/prometheus-uneven.log" 2>&1 &
  UNEVEN_OLD_PID=$!
  wait_http "http://127.0.0.1:$UNEVEN_OLD_PORT/-/ready" "$UNEVEN_OLD_PID" "$TMP/prometheus-uneven.log" -f || fail=1
  "$TMP/export-prom" --dir "$uneven" --listen "127.0.0.1:$UNEVEN_DIR_PORT" --lookback 20s \
    >"$TMP/export-prom-uneven.log" 2>&1 &
  UNEVEN_DIR_PID=$!
  wait_http "http://127.0.0.1:$UNEVEN_DIR_PORT/" "$UNEVEN_DIR_PID" "$TMP/export-prom-uneven.log" || fail=1
fi
if [ "$fail" -eq 0 ]; then
  uneven_query='kube_pod_labels{pod="synthetic-decode-0"}'
  fetch_instant "$UNEVEN_OLD_PORT" "$uneven_query" 1700000075 "$TMP/old.uneven.json"
  fetch_instant "$UNEVEN_DIR_PORT" "$uneven_query" 1700000075 "$TMP/dir.uneven.json"
  if ! python3 -I "$TMP/compare.py" "uneven-starts instant query" "$TMP/old.uneven.json" "$TMP/dir.uneven.json" 2>"$TMP/cmp.err"; then
    echo "FAIL: $(cat "$TMP/cmp.err")" >&2
    fail=1
  elif ! python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); r=(d.get("data") or {}).get("result") or []; sys.exit(0 if r else 1)' "$TMP/dir.uneven.json"; then
    echo "FAIL: uneven-starts query returned no sample: $(cat "$TMP/dir.uneven.json")" >&2
    fail=1
  fi
fi

# 9. Refusals match the converter: a missing chunk and a stray .json name.
bad_missing="$TMP/bad-missing"
mkdir -p "$bad_missing"
cp "$FIX"/*.json "$bad_missing/"
rm "$bad_missing/kube_pod_labels.1700000120.json"
if "$TMP/export-prom" --dir "$bad_missing" --preflight >/dev/null 2>"$TMP/bad.err"; then
  echo "FAIL: export-prom accepted an export with a missing chunk" >&2
  fail=1
elif ! grep -q "chunks have no file: kube_pod_labels.1700000120" "$TMP/bad.err"; then
  echo "FAIL: a missing chunk was not named: $(cat "$TMP/bad.err")" >&2
  fail=1
fi
if python3 "$CONVERT" -o "$TMP/bad.om" "$bad_missing"/*.json 2>"$TMP/badconv.err"; then
  echo "FAIL: the converter accepted an export with a missing chunk" >&2
  fail=1
fi

bad_stray="$TMP/bad-stray"
mkdir -p "$bad_stray"
cp "$FIX"/*.json "$bad_stray/"
printf '{}\n' > "$bad_stray/stray.json"
if "$TMP/export-prom" --dir "$bad_stray" --preflight >/dev/null 2>"$TMP/bad.err"; then
  echo "FAIL: export-prom accepted a stray .json file" >&2
  fail=1
elif ! grep -q "stray.json is not named METRIC.CHUNKSTART.json" "$TMP/bad.err"; then
  echo "FAIL: a stray .json file was not named: $(cat "$TMP/bad.err")" >&2
  fail=1
fi
if python3 "$CONVERT" -o "$TMP/bad.om" "$bad_stray"/*.json 2>"$TMP/badconv.err"; then
  echo "FAIL: the converter accepted a stray .json file" >&2
  fail=1
fi

# Trailing bytes after the JSON object are refused at startup naming the file.
bad_trailing="$TMP/bad-trailing"
mkdir -p "$bad_trailing"
cp "$FIX"/*.json "$bad_trailing/"
printf '}}}garbage' >> "$bad_trailing/kube_pod_labels.1700000000.json"
if "$TMP/export-prom" --dir "$bad_trailing" --preflight >/dev/null 2>"$TMP/bad.err"; then
  echo "FAIL: export-prom accepted trailing bytes after the JSON object" >&2
  fail=1
elif ! grep -q "kube_pod_labels.1700000000.json" "$TMP/bad.err" || ! grep -q "trailing data" "$TMP/bad.err"; then
  echo "FAIL: trailing-data refusal did not name the file and the error: $(cat "$TMP/bad.err")" >&2
  fail=1
fi
if python3 "$CONVERT" -o "$TMP/bad.om" "$bad_trailing"/*.json 2>"$TMP/badconv.err"; then
  echo "FAIL: the converter accepted trailing bytes after the JSON object" >&2
  fail=1
fi

# A member that looks like a chunk file (case variant / extra suffix) is refused.
bad_chunklike="$TMP/bad-chunklike"
mkdir -p "$bad_chunklike"
cp "$FIX"/*.json "$bad_chunklike/"
cp "$FIX/kube_pod_labels.1700000120.json" "$bad_chunklike/kube_pod_labels.1700000120.JSON"
if "$TMP/export-prom" --dir "$bad_chunklike" --preflight >/dev/null 2>"$TMP/bad.err"; then
  echo "FAIL: export-prom accepted a .JSON chunk-like member" >&2
  fail=1
elif ! grep -q "kube_pod_labels.1700000120.JSON" "$TMP/bad.err" || ! grep -q "looks like a metric chunk file" "$TMP/bad.err"; then
  echo "FAIL: chunk-like refusal did not name the member: $(cat "$TMP/bad.err")" >&2
  fail=1
fi

# pack refuses an input with a skipped .json file and leaves no output zip.
bad_pack="$TMP/bad-pack"
mkdir -p "$bad_pack"
cp "$FIX"/*.json "$bad_pack/"
printf '{}\n' > "$bad_pack/notes.json"
if "$TMP/export-prom" pack --in "$bad_pack" --out "$TMP/bad-pack.zip" >/dev/null 2>"$TMP/bad.err"; then
  echo "FAIL: export-prom pack accepted a skipped .json file" >&2
  fail=1
elif ! grep -q "notes.json" "$TMP/bad.err" || ! grep -q "refusing to drop" "$TMP/bad.err"; then
  echo "FAIL: pack skipped-.json refusal did not name the file: $(cat "$TMP/bad.err")" >&2
  fail=1
fi
if [ -e "$TMP/bad-pack.zip" ]; then
  echo "FAIL: export-prom pack left an output zip after refusing a skipped .json file" >&2
  fail=1
fi

# A .tgz is refused with the explanation and the suggestion to pack it.
: > "$TMP/export.tgz"
if "$TMP/export-prom" --dir "$TMP/export.tgz" --preflight >/dev/null 2>"$TMP/bad.err"; then
  echo "FAIL: export-prom accepted a .tgz archive" >&2
  fail=1
elif ! grep -q "not seekable" "$TMP/bad.err" || ! grep -q "pack" "$TMP/bad.err"; then
  echo "FAIL: the .tgz refusal does not explain and suggest pack: $(cat "$TMP/bad.err")" >&2
  fail=1
fi

# pack refuses an input with no export files and leaves no output zip behind.
empty_pack="$TMP/empty-pack-in"
mkdir -p "$empty_pack"
if "$TMP/export-prom" pack --in "$empty_pack" --out "$TMP/empty.zip" >/dev/null 2>"$TMP/bad.err"; then
  echo "FAIL: export-prom pack wrote a zip for an input with no export files" >&2
  fail=1
elif ! grep -q "no export files found" "$TMP/bad.err" || ! grep -qF "$empty_pack" "$TMP/bad.err"; then
  echo "FAIL: the empty pack refusal did not name the input and say no export files were found: $(cat "$TMP/bad.err")" >&2
  fail=1
fi
if [ -e "$TMP/empty.zip" ]; then
  echo "FAIL: export-prom pack left an output zip after refusing an input with no export files" >&2
  fail=1
fi

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "ok: export-prom matches the old load path on $identical of $total synthetic queries (directory and packed zip), keeps window/policy/epp-config/restarts files in pack, and refuses broken exports as the converter does"
