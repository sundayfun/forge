#!/usr/bin/env bash
set -euo pipefail

cluster_name="${KIND_CLUSTER_NAME:-forge-underlay}"
created=0
if ! kind get clusters | grep -Fxq "${cluster_name}"; then
  created=1
fi

cleanup() {
  if [[ "${created}" == "1" && "${KEEP_KIND:-0}" != "1" ]]; then
    KIND_CLUSTER_NAME="${cluster_name}" bash scripts/kind-down.sh
  fi
}
trap cleanup EXIT

KIND_CLUSTER_NAME="${cluster_name}" bash scripts/kind-up.sh
KIND_CLUSTER_NAME="${cluster_name}" FORGE_WORKLOAD_CLUSTER_BACKEND=local bash scripts/kind-install.sh
KIND_CLUSTER_NAME="${cluster_name}" bash scripts/baremetal-sim.sh
