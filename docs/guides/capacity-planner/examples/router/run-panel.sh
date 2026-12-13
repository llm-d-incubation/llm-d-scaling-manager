#!/usr/bin/env bash
# Starts the capacity panel on this Mac, reading Prometheus through Grafana.
# Open http://127.0.0.1:8080/panel once it runs; Ctrl-C stops it.
#
# Set before running:
#   GRAFANA_URL          your Grafana address, https only, e.g. https://grafana.example.com
#   GRAFANA_COOKIE_FILE  a file holding your grafana_session value (see install-macos.md, step 4)
#     or GRAFANA_TOKEN_FILE  a file holding a Grafana service-account token (preferred); give one of the two
# Optional:
#   NAMESPACE    the namespace the models run in (default below)
#   ACCELERATOR  the accelerator, used where kube-state-metrics gives none (default below)
#   LISTEN       the address to serve on (default 127.0.0.1:8080; loopback only)
#   PLANNER      the planner binary (default: bin/capacity-planner of this checkout, built with
#                make capacity-planner; else a downloaded darwin binary next to this script)
#
# The engine arguments are the fleet's as last read; check them against the cluster when they change.
set -euo pipefail

die() {
  echo "run-panel.sh: $*" >&2
  exit 1
}

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)" || die "cannot find the folder this script is in"

namespace="${NAMESPACE:-glm53-serving}"
accelerator="${ACCELERATOR:-NVIDIA-H100-80GB-HBM3}"
listen="${LISTEN:-127.0.0.1:8080}"

[ -n "${GRAFANA_URL:-}" ] || die "set GRAFANA_URL to your Grafana address, e.g. export GRAFANA_URL=https://<your-grafana-url>"
case "${GRAFANA_URL}" in
  https://*) ;;
  *) die "GRAFANA_URL must start with https:// (the planner never sends a credential over http): ${GRAFANA_URL}" ;;
esac

if [ -n "${GRAFANA_COOKIE_FILE:-}" ] && [ -n "${GRAFANA_TOKEN_FILE:-}" ]; then
  die "set GRAFANA_COOKIE_FILE or GRAFANA_TOKEN_FILE, not both"
elif [ -n "${GRAFANA_TOKEN_FILE:-}" ]; then
  [ -r "${GRAFANA_TOKEN_FILE}" ] || die "GRAFANA_TOKEN_FILE is not a readable file: ${GRAFANA_TOKEN_FILE}"
  credential=(--bearer-token-file "${GRAFANA_TOKEN_FILE}")
elif [ -n "${GRAFANA_COOKIE_FILE:-}" ]; then
  [ -r "${GRAFANA_COOKIE_FILE}" ] || die "GRAFANA_COOKIE_FILE is not a readable file: ${GRAFANA_COOKIE_FILE}"
  credential=(--grafana-cookie-file "${GRAFANA_COOKIE_FILE}")
else
  die "set GRAFANA_COOKIE_FILE (a file holding your grafana_session value) or GRAFANA_TOKEN_FILE (a file holding a Grafana token); see install-macos.md, step 4"
fi

repo_planner="${here}/../../../../../bin/capacity-planner"
if [ -z "${PLANNER:-}" ] && [ -x "${repo_planner}" ]; then
  # Built from this checkout with make capacity-planner (install-macos.md, step 2).
  PLANNER="$(cd "$(dirname "${repo_planner}")" && pwd)/capacity-planner"
fi
if [ -z "${PLANNER:-}" ]; then
  case "$(uname -s)/$(uname -m)" in
    Darwin/arm64) arch=darwin-arm64 ;;
    Darwin/x86_64) arch=darwin-amd64 ;;
    *) die "no planner found: build it with make capacity-planner at the top of this checkout, or set PLANNER to a planner binary for this machine ($(uname -s)/$(uname -m))" ;;
  esac
  # A loop, not an array: macOS ships bash 3.2, where an empty array under set -u is an error.
  n=0
  for f in "${here}"/capacity-planner-*-"${arch}"; do
    if [ -e "${f}" ]; then
      n=$((n + 1))
      PLANNER="${f}"
    fi
  done
  [ "${n}" -eq 1 ] || die "no planner found: run make capacity-planner at the top of this checkout (install-macos.md, step 2), or set PLANNER to the planner binary"
fi
[ -x "${PLANNER}" ] || die "${PLANNER} is not executable: rebuild it with make capacity-planner, or run chmod +x on it"

for f in router-config.yaml router-config-decode.yaml router-coordinator.yaml; do
  [ -r "${here}/${f}" ] || die "missing ${f} next to this script (${here})"
done

decode_args='--max-model-len 1048576 --kv-cache-dtype fp8 --speculative-config {"method":"mtp","num_speculative_tokens":3} --enable-prefix-caching --enable-expert-parallel --tensor-parallel-size 8 --data-parallel-size 4 --data-parallel-size-local 1 --moe-backend deep_gemm --all2all-backend deepep_low_latency --max-num-seqs 64 --max-num-batched-tokens 256 --long-prefill-token-threshold 256 --enable-prompt-tokens-details'
prefill_args='--max-model-len 1048576 --kv-cache-dtype fp8 --block-size 64 --speculative-config {"method":"mtp","num_speculative_tokens":1} --enable-expert-parallel --tensor-parallel-size 1 --prefill-context-parallel-size 8 --decode-context-parallel-size 8 --dcp-comm-backend ag_rs --data-parallel-size 4 --data-parallel-size-local 1 --moe-backend deep_gemm --all2all-backend deepep_high_throughput --max-num-batched-tokens 8192 --long-prefill-token-threshold 4096 --max-num-seqs 4 --gpu-memory-utilization 0.93 --enforce-eager --enable-prompt-tokens-details'

echo "run-panel.sh: $("${PLANNER}" version)"
echo "run-panel.sh: open http://${listen}/panel once the server says it listens; Ctrl-C stops it"
exec "${PLANNER}" serve \
  --grafana "${GRAFANA_URL}" \
  "${credential[@]}" \
  --namespace "${namespace}" --kube-state-metrics --engine vllm \
  --accelerator "${accelerator}" \
  --engine-args "${decode_args}" --prefill-engine-args "${prefill_args}" \
  --router-config "role=prefill:${here}/router-config.yaml" \
  --router-config "role=decode:${here}/router-config-decode.yaml" \
  --router-config "coordinator=${here}/router-coordinator.yaml" \
  --listen "${listen}"
