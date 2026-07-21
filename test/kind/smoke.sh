#!/usr/bin/env bash
set -euo pipefail

cluster_name="${KIND_CLUSTER_NAME:-forge-underlay}"
runtime_sim_image="${FORGE_RUNTIME_SIM_IMAGE:-forge-runtime-sim:dev}"
context="kind-${cluster_name}"
suffix="$(date +%s)-$$"
tenant="smoke-${suffix}"
namespace="forge-${tenant}"
predictive_profile="predictive-${suffix}"
llmd_profile="llmd-${suffix}"
training_run="train-${suffix}"
predictive_model="predictive-${suffix}"
llmd_model="llmd-${suffix}"
training_cluster="training-${suffix}"
inference_cluster="inference-${suffix}"
training_pool="training-pool-${suffix}"
inference_pool="inference-pool-${suffix}"
base_port="${FORGE_SMOKE_BASE_PORT:-$((30000 + ($$ % 5000) * 5))}"
api_port="${base_port}"
artifact_port="$((base_port + 1))"
predictive_port="$((base_port + 2))"
llmd_port="$((base_port + 3))"
pids=()

for command in curl go jq kubectl; do
  command -v "${command}" >/dev/null || {
    echo "required command is missing: ${command}" >&2
    exit 1
  }
done

kubectl config use-context "${context}" >/dev/null

cleanup() {
  local exit_code=$?
  for pid in "${pids[@]:-}"; do
    kill "${pid}" 2>/dev/null || true
    wait "${pid}" 2>/dev/null || true
  done
  kubectl delete tenant "${tenant}" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  kubectl delete inferenceprofile "${predictive_profile}" "${llmd_profile}" --ignore-not-found >/dev/null 2>&1 || true
  kubectl delete namespace "${namespace}" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  if [[ ${exit_code} -ne 0 ]]; then
    echo "smoke test failed; current Forge resources:" >&2
    kubectl get tenant,gpunode,inferenceprofile -o wide >&2 || true
    kubectl -n "${namespace}" get workloadcluster,trainingrun,modeldeployment,job,pod,service >&2 || true
    kubectl -n forge-system logs deployment/forge-controller --tail=100 >&2 || true
  fi
  return "${exit_code}"
}
trap cleanup EXIT

start_forward() {
  local resource=$1
  local mapping=$2
  if [[ -n "${3:-}" ]]; then
    kubectl -n "$3" port-forward "${resource}" "${mapping}" >/tmp/forge-port-forward-"${suffix}".log 2>&1 &
  else
    kubectl port-forward "${resource}" "${mapping}" >/tmp/forge-port-forward-"${suffix}".log 2>&1 &
  fi
  pids+=("$!")
}

wait_http() {
  local url=$1
  for _ in $(seq 1 60); do
    if curl --fail --silent --show-error "${url}" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  echo "timed out waiting for ${url}" >&2
  return 1
}

wait_phase() {
  local resource=$1
  local name=$2
  local expected=$3
  for _ in $(seq 1 120); do
    if [[ -n "${4:-}" ]]; then
      phase="$(kubectl -n "$4" get "${resource}" "${name}" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
    else
      phase="$(kubectl get "${resource}" "${name}" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
    fi
    if [[ "${phase}" == "${expected}" ]]; then
      return 0
    fi
    if [[ "${phase}" == "Failed" ]]; then
      echo "${resource}/${name} entered Failed" >&2
      if [[ -n "${4:-}" ]]; then
        kubectl -n "$4" get "${resource}" "${name}" -o yaml >&2
      else
        kubectl get "${resource}" "${name}" -o yaml >&2
      fi
      return 1
    fi
    sleep 1
  done
  echo "timed out waiting for ${resource}/${name} phase ${expected}" >&2
  return 1
}

forge() {
  go run ./cli/cmd/forge --api "http://127.0.0.1:${api_port}" "$@"
}

echo "starting Forge API connection"
start_forward service/forge-apiserver "${api_port}:8080" forge-system
wait_http "http://127.0.0.1:${api_port}/healthz"

echo "creating inference profiles"
forge profile create "${predictive_profile}" --engine KServe --runtime custom --image "${runtime_sim_image}" --local-simulation >/dev/null
forge profile create "${llmd_profile}" --engine LLMD --runtime llm-d --image "${runtime_sim_image}" --local-simulation --tensor-parallelism 1 >/dev/null
wait_phase inferenceprofile "${predictive_profile}" Ready
wait_phase inferenceprofile "${llmd_profile}" Ready

echo "creating a tenant, explicit WorkloadClusters, and overlay NodePools"
forge tenant create "${tenant}" --training-gpus 1 --inference-gpus 2 >/dev/null
forge cluster create "${tenant}" "${training_cluster}" --purpose training >/dev/null
forge cluster create "${tenant}" "${inference_cluster}" --purpose inference >/dev/null
wait_phase workloadcluster "${training_cluster}" Ready "${namespace}"
wait_phase workloadcluster "${inference_cluster}" Ready "${namespace}"
forge nodepool create "${tenant}" "${training_cluster}" "${training_pool}" --replicas 1 --gpus 1 --simulated-gpu >/dev/null
forge nodepool create "${tenant}" "${inference_cluster}" "${inference_pool}" --replicas 2 --gpus 1 --simulated-gpu >/dev/null
wait_phase nodepool "${training_pool}" Ready "${namespace}"
wait_phase nodepool "${inference_pool}" Ready "${namespace}"

echo "running simulated training and verifying its artifact"
forge train submit "${tenant}" "${training_run}" --cluster "${training_cluster}" --image "${runtime_sim_image}" --nodes 1 --gpus-per-node 1 --output "artifact://smoke/${training_run}" >/dev/null
wait_phase trainingrun "${training_run}" Succeeded "${namespace}"
start_forward service/forge-artifacts "${artifact_port}:8080" forge-system
wait_http "http://127.0.0.1:${artifact_port}/healthz"
curl --fail --silent --show-error "http://127.0.0.1:${artifact_port}/artifacts/${namespace}/${training_run}" | jq -e --arg run "${training_run}" '.run == $run and .status == "succeeded"' >/dev/null

echo "deploying predictive KServe and llm-d/KServe profiles"
forge model deploy "${tenant}" "${predictive_model}" --cluster "${inference_cluster}" --profile "${predictive_profile}" --model "artifact://smoke/${training_run}" --replicas 1 >/dev/null
forge model deploy "${tenant}" "${llmd_model}" --cluster "${inference_cluster}" --profile "${llmd_profile}" --model "hf://forge/smoke-llm" --replicas 1 >/dev/null
wait_phase modeldeployment "${predictive_model}" Ready "${namespace}"
wait_phase modeldeployment "${llmd_model}" Ready "${namespace}"

kubectl -n "${namespace}" get inferenceservice "${predictive_model}" >/dev/null
kubectl -n "${namespace}" get llminferenceservice "${llmd_model}" >/dev/null
kubectl -n "${namespace}" get inferencepool "${llmd_model}" >/dev/null
kubectl -n "${namespace}" get httproute "${llmd_model}" >/dev/null

echo "calling both inference endpoints"
start_forward "service/model-${predictive_model}" "${predictive_port}:8080" "${namespace}"
wait_http "http://127.0.0.1:${predictive_port}/healthz"
curl --fail --silent --show-error -X POST "http://127.0.0.1:${predictive_port}/predict" -H 'Content-Type: application/json' -d '{"instances":[1,2,3]}' | jq -e '.runtime == "forge-predictive-sim"' >/dev/null

start_forward "service/model-${llmd_model}" "${llmd_port}:8080" "${namespace}"
wait_http "http://127.0.0.1:${llmd_port}/healthz"
curl --fail --silent --show-error -X POST "http://127.0.0.1:${llmd_port}/v1/chat/completions" -H 'Content-Type: application/json' -d '{"model":"forge/smoke-llm","messages":[{"role":"user","content":"hello forge"}]}' | jq -e '.choices[0].message.content == "simulated response: hello forge"' >/dev/null

echo "deleting workloads"
forge model delete "${tenant}" "${predictive_model}" >/dev/null
forge model delete "${tenant}" "${llmd_model}" >/dev/null
forge train cancel "${tenant}" "${training_run}" >/dev/null

echo "kind smoke test passed: explicit clusters/node pools, training artifact, predictive KServe, and llm-d/KServe"
