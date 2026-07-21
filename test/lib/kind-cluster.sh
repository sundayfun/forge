#!/usr/bin/env bash

forge_repository_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

kind_cluster_exists() {
  local cluster_name=$1
  kind get clusters | grep -Fxq "${cluster_name}"
}

kind_cluster_up() {
  local cluster_name=$1
  local config=$2
  (
    cd "${forge_repository_root}" || exit
    KIND_CLUSTER_NAME="${cluster_name}" KIND_CONFIG="${config}" bash test/kind/up.sh
  )
}

kind_cluster_install() {
  local cluster_name=$1
  local backend=$2
  (
    cd "${forge_repository_root}" || exit
    KIND_CLUSTER_NAME="${cluster_name}" FORGE_WORKLOAD_CLUSTER_BACKEND="${backend}" bash test/kind/install.sh
  )
}

kind_cluster_down() {
  local cluster_name=$1
  (
    cd "${forge_repository_root}" || exit
    KIND_CLUSTER_NAME="${cluster_name}" bash test/kind/down.sh
  )
}
