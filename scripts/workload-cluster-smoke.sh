#!/usr/bin/env bash
set -euo pipefail

tenant="${FORGE_TEST_TENANT:-local}"
cluster="${FORGE_TEST_CLUSTER:-dev}"
pool="${FORGE_TEST_NODEPOOL:-workers}"
namespace="forge-${tenant}"
api="${FORGE_API:-http://127.0.0.1:18080}"
kubeconfig="${FORGE_TEST_KUBECONFIG:-bin/${tenant}-${cluster}.kubeconfig}"

for command in go kubectl; do
  command -v "${command}" >/dev/null || {
    echo "required command is missing: ${command}" >&2
    exit 1
  }
done

forge() {
  go run ./cli/cmd/forge --api "${api}" "$@"
}

if ! kubectl get tenant "${tenant}" >/dev/null 2>&1; then
  forge tenant create "${tenant}" --training-gpus 1 --inference-gpus 1 >/dev/null
fi

for _ in $(seq 1 60); do
  [[ "$(kubectl get tenant "${tenant}" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || true)" == "True" ]] && break
  sleep 1
done

if ! kubectl -n "${namespace}" get workloadcluster "${cluster}" >/dev/null 2>&1; then
  forge cluster create "${tenant}" "${cluster}" --purpose training >/dev/null
fi

echo "waiting for WorkloadCluster/${cluster} CCP and add-ons"
for _ in $(seq 1 240); do
  phase="$(kubectl -n "${namespace}" get workloadcluster "${cluster}" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
  [[ "${phase}" == "Ready" ]] && break
  if [[ "${phase}" == "Failed" ]]; then
    kubectl -n "${namespace}" get workloadcluster "${cluster}" -o yaml >&2
    exit 1
  fi
  sleep 3
done
[[ "${phase:-}" == "Ready" ]] || { echo "WorkloadCluster did not become Ready" >&2; exit 1; }

if ! kubectl -n "${namespace}" get nodepool "${pool}" >/dev/null 2>&1; then
  forge nodepool create "${tenant}" "${cluster}" "${pool}" --replicas 1 --cpus 2 --memory 4Gi >/dev/null
fi

echo "waiting for NodePool/${pool} and its Lima-backed MachineDeployment"
for _ in $(seq 1 300); do
  phase="$(kubectl -n "${namespace}" get nodepool "${pool}" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
  [[ "${phase}" == "Ready" ]] && break
  sleep 3
done
[[ "${phase:-}" == "Ready" ]] || { kubectl -n "${namespace}" get nodepool "${pool}" -o yaml >&2; exit 1; }

mkdir -p "$(dirname "${kubeconfig}")"
forge cluster kubeconfig "${tenant}" "${cluster}" --output "${kubeconfig}"
kubectl --kubeconfig "${kubeconfig}" wait --for=condition=Ready nodes --all --timeout=5m

echo "underlay NodePool status:"
kubectl -n "${namespace}" get nodepool "${pool}" -o wide
echo "workload-cluster overlay nodes:"
kubectl --kubeconfig "${kubeconfig}" get nodes -o wide
echo "workload cluster smoke test passed; kubeconfig: ${kubeconfig}"
