#!/usr/bin/env bash
# The collector's per-pod vLLM queries fold a pod's data-parallel ranks the way
# the collector merges ranks that run their own API servers, and leave a pod
# with one rank exactly as before.
#
# A query that takes a max over a pod's ranks parses, returns one row per pod
# and looks healthy; it only prices the busiest rank as the whole pod. promtool
# evaluates the queries on synthetic per-rank series: one pod of eight ranks
# behind one API server, one ordinary pod scraped twice, a pod of two ranks
# scraped twice, and a pod of two ranks whose gauges carry one copy per API
# server process (issue ev-shindin/llm-scaling-manager#150).
#
# The fixture's exprs are the queries the registry builds; the Go test
# TestPerPodQueriesMatchPromtoolFixture fails if either side changes alone.
#
# A second fixture evaluates the scheduler flow-control queue queries over two
# namespaces serving the same model name. Grouped by model name alone they
# returned one summed series, and the idle namespace read the busy one's queue
# as its own demand (TestEPPQueueQueriesMatchPromtoolFixture pins its exprs).
#
# A third fixture evaluates the router queries in every router layout: one
# EPP, EPP replicas with a standby, one EPP per pool, and a coordinator in
# front of a prefill and a decode EPP, where each EPP counts a request once
# per phase (internal/collector/registration/router_layout.go). It is
# generated from the Go test TestRouterLayoutFixture, which fails if the
# fixture and the registry's queries disagree.
#
# PROMTOOL is the promtool binary (make promtool installs a pinned one).
set -u

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PROMTOOL=${PROMTOOL:-promtool}
FIXTURE="$ROOT/internal/collector/registration/testdata/per-pod-queries.test.yaml"

if ! command -v "$PROMTOOL" >/dev/null 2>&1; then
  echo "FAIL: promtool not found (PROMTOOL=$PROMTOOL); run make promtool" >&2
  exit 1
fi
if [ ! -f "$FIXTURE" ]; then
  echo "FAIL: $FIXTURE is missing" >&2
  exit 1
fi
# An empty fixture passes promtool; count the cases it holds first.
N=$(grep -c '^      - expr:' "$FIXTURE")
if [ "$N" -ne 24 ]; then
  echo "FAIL: $N query cases in $(basename "$FIXTURE"), not 24. Update the count deliberately." >&2
  exit 1
fi
if ! (cd "$(dirname "$FIXTURE")" && "$PROMTOOL" test rules "$(basename "$FIXTURE")"); then
  echo "FAIL: a per-pod query does not fold data-parallel ranks as the collector expects" >&2
  exit 1
fi
echo "ok: the per-pod queries fold data-parallel ranks ($N queries)"

# The SGLang queries over the scheduler's series, which SGLang exports once
# per data-parallel rank (dp_rank): a pod of two data-parallel attention
# ranks each reported by two tensor ranks, a pod without data parallelism
# scraped twice, and a pod whose pool gauge is missing
# (TestSGLangPerPodQueriesMatchPromtoolFixture pins its exprs).
SFIXTURE="$ROOT/internal/collector/registration/testdata/sglang-per-pod-queries.test.yaml"
if [ ! -f "$SFIXTURE" ]; then
  echo "FAIL: $SFIXTURE is missing" >&2
  exit 1
fi
SN=$(grep -c '^      - expr:' "$SFIXTURE")
if [ "$SN" -ne 12 ]; then
  echo "FAIL: $SN query cases in $(basename "$SFIXTURE"), not 12. Update the count deliberately." >&2
  exit 1
fi
if ! (cd "$(dirname "$SFIXTURE")" && "$PROMTOOL" test rules "$(basename "$SFIXTURE")"); then
  echo "FAIL: an SGLang query does not fold data-parallel ranks as the collector expects" >&2
  exit 1
fi
echo "ok: the SGLang queries fold data-parallel ranks ($SN queries)"

QFIXTURE="$ROOT/internal/collector/registration/testdata/epp-queue-namespace.test.yaml"
if [ ! -f "$QFIXTURE" ]; then
  echo "FAIL: $QFIXTURE is missing" >&2
  exit 1
fi
QN=$(grep -c '^      - expr:' "$QFIXTURE")
if [ "$QN" -ne 2 ]; then
  echo "FAIL: $QN query cases in $(basename "$QFIXTURE"), not 2. Update the count deliberately." >&2
  exit 1
fi
if ! (cd "$(dirname "$QFIXTURE")" && "$PROMTOOL" test rules "$(basename "$QFIXTURE")"); then
  echo "FAIL: a scheduler queue query does not keep namespaces apart" >&2
  exit 1
fi
echo "ok: the scheduler queue queries keep each namespace's queue apart ($QN queries)"

LFIXTURE="$ROOT/internal/collector/registration/testdata/router-layouts.test.yaml"
if [ ! -f "$LFIXTURE" ]; then
  echo "FAIL: $LFIXTURE is missing" >&2
  exit 1
fi
LN=$(grep -c '^      - expr:' "$LFIXTURE")
if [ "$LN" -ne 49 ]; then
  echo "FAIL: $LN query cases in $(basename "$LFIXTURE"), not 49. Update the count deliberately." >&2
  exit 1
fi
if ! (cd "$(dirname "$LFIXTURE")" && "$PROMTOOL" test rules "$(basename "$LFIXTURE")"); then
  echo "FAIL: a router query counts a request more than once, or not at all, in some router layout" >&2
  exit 1
fi
echo "ok: the router queries count each request once in every router layout ($LN queries)"
