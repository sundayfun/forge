#!/usr/bin/env bash
set -euo pipefail

test_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=../lib/kind-cluster.sh
source "${test_root}/lib/kind-cluster.sh"

cluster_name="${KIND_CLUSTER_NAME:-forge-underlay}"
config="${KIND_CONFIG:-test/kind/config.yaml}"
backend="${FORGE_WORKLOAD_CLUSTER_BACKEND:-local}"
created=0

if ! kind_cluster_exists "${cluster_name}"; then
  created=1
fi

cleanup() {
  if [[ "${created}" == "1" && "${KEEP_KIND:-0}" != "1" ]]; then
    kind_cluster_down "${cluster_name}"
  fi
}
trap cleanup EXIT

kind_cluster_up "${cluster_name}" "${config}"
kind_cluster_install "${cluster_name}" "${backend}"
(
  cd "${test_root}/.." || exit
  KIND_CLUSTER_NAME="${cluster_name}" bash test/kind/smoke.sh
)
