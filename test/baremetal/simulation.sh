#!/usr/bin/env bash
set -euo pipefail

cluster_name="${KIND_CLUSTER_NAME:-forge-underlay}"
context="kind-${cluster_name}"
suffix="$(date +%s)-$$"
node="baremetal-sim-${suffix}"
bundle="/tmp/forge-enrollment-${suffix}.json"
api_port="${FORGE_BAREMETAL_API_PORT:-$((20000 + $$ % 10000))}"
agent_port="${FORGE_BAREMETAL_AGENT_PORT:-$((api_port + 1))}"
pids=()

for command in curl go kubectl; do
  command -v "${command}" >/dev/null || { echo "required command is missing: ${command}" >&2; exit 1; }
done

cleanup() {
  local exit_code=$?
  for pid in "${pids[@]:-}"; do
    kill "${pid}" 2>/dev/null || true
    wait "${pid}" 2>/dev/null || true
  done
  kubectl delete gpunode "${node}" --ignore-not-found >/dev/null 2>&1 || true
  kubectl -n forge-system delete hostprovision "${node}-one" "${node}-two" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  kubectl -n forge-system delete secret "${node}-bootstrap" --ignore-not-found >/dev/null 2>&1 || true
  kubectl -n forge-system set env deployment/forge-apiserver FORGE_AGENT_PUBLIC_ENDPOINT- >/dev/null 2>&1 || true
  rm -f "${bundle}"
  return "${exit_code}"
}
trap cleanup EXIT

kubectl config use-context "${context}" >/dev/null
kubectl -n forge-system set env deployment/forge-apiserver FORGE_AGENT_PUBLIC_ENDPOINT="https://localhost:${agent_port}" >/dev/null
kubectl -n forge-system rollout status deployment/forge-apiserver deployment/forge-host-provider --timeout=180s
kubectl -n forge-system port-forward service/forge-apiserver "${api_port}:8080" >/tmp/forge-baremetal-api-${suffix}.log 2>&1 &
pids+=("$!")
kubectl -n forge-system port-forward service/forge-host-provider "${agent_port}:8443" >/tmp/forge-baremetal-agent-${suffix}.log 2>&1 &
pids+=("$!")
for _ in $(seq 1 60); do
  if ! kill -0 "${pids[0]}" 2>/dev/null || ! kill -0 "${pids[1]}" 2>/dev/null; then
    echo "a bare-metal simulator port-forward exited early" >&2
    cat /tmp/forge-baremetal-api-${suffix}.log /tmp/forge-baremetal-agent-${suffix}.log >&2 || true
    exit 1
  fi
  curl -fsS "http://127.0.0.1:${api_port}/healthz" >/dev/null 2>&1 && break
  sleep 1
done

go run ./cli/cmd/forge --api "http://127.0.0.1:${api_port}" node register "${node}" --address 192.0.2.10 --label site=sim >/dev/null
go run ./cli/cmd/forge --api "http://127.0.0.1:${api_port}" node enrollment create "${node}" --output "${bundle}" >/dev/null
go run ./host-agent/cmd/forge-fake-host-agent --bundle "${bundle}" >/tmp/forge-baremetal-fake-${suffix}.log 2>&1 &
pids+=("$!")
kubectl wait --for=jsonpath='{.status.phase}'=Free "gpunode/${node}" --timeout=90s

kubectl -n forge-system create secret generic "${node}-bootstrap" --from-literal=value='#cloud-config' >/dev/null
create_provision() {
  local name=$1
  kubectl apply -f - <<EOF
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: HostProvision
metadata:
  name: ${name}
  namespace: forge-system
  labels:
    forge.sunday.fun/node-pool: simulated
    forge.sunday.fun/purpose: Training
spec:
  clusterName: simulated
  machineName: ${name}
  hostClassRef: baremetal-nvidia
  selector:
    matchLabels: {site: sim}
  resources:
    cpus: 8
    memory: 32Gi
    disk: 100Gi
    architecture: amd64
    gpuModel: NVIDIA A100
    gpuCount: 1
  bootstrapSecretRef: {name: ${node}-bootstrap}
  agentTokenSecretRef: {name: unused}
EOF
}

create_provision "${node}-one"
kubectl -n forge-system wait --for=jsonpath='{.status.phase}'=Running "hostprovision/${node}-one" --timeout=120s
kubectl -n forge-system delete hostprovision "${node}-one" --wait=true --timeout=120s
kubectl wait --for=jsonpath='{.status.phase}'=Free "gpunode/${node}" --timeout=90s
create_provision "${node}-two"
kubectl -n forge-system wait --for=jsonpath='{.status.phase}'=Running "hostprovision/${node}-two" --timeout=120s
kubectl -n forge-system delete hostprovision "${node}-two" --wait=true --timeout=120s
kubectl wait --for=jsonpath='{.status.phase}'=Free "gpunode/${node}" --timeout=90s

echo "bare-metal simulation passed: enrollment, mTLS, allocation, cleanup, and reassignment"
