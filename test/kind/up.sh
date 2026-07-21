#!/usr/bin/env bash
set -euo pipefail

cluster_name="${KIND_CLUSTER_NAME:-forge-underlay}"
config="${KIND_CONFIG:-test/kind/config.yaml}"
context="kind-${cluster_name}"

for command in docker kind kubectl; do
  command -v "${command}" >/dev/null || {
    echo "required command is missing: ${command}" >&2
    exit 1
  }
done

docker info >/dev/null

if kind get clusters | grep -Fxq "${cluster_name}"; then
  echo "underlay cluster ${cluster_name} already exists"
else
  if [[ ! -f "${config}" ]]; then
    echo "kind config not found: ${config}" >&2
    exit 1
  fi
  echo "creating underlay cluster ${cluster_name} from ${config}"
  kind create cluster --name "${cluster_name}" --config "${config}"
fi

kubectl config use-context "${context}" >/dev/null
kubectl wait --for=condition=Ready nodes --all --timeout=180s
echo "underlay cluster ${cluster_name} is ready"
