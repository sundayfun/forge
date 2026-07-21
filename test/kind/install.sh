#!/usr/bin/env bash
set -euo pipefail

cluster_name="${KIND_CLUSTER_NAME:-forge-underlay}"
controller_image="${FORGE_CONTROLLER_IMAGE:-forge-controller:dev}"
apiserver_image="${FORGE_APISERVER_IMAGE:-forge-apiserver:dev}"
capi_provider_image="${FORGE_CAPI_PROVIDER_IMAGE:-forge-capi-provider:dev}"
host_provider_image="${FORGE_HOST_PROVIDER_IMAGE:-forge-host-provider:dev}"
runtime_sim_image="${FORGE_RUNTIME_SIM_IMAGE:-forge-runtime-sim:dev}"
images=("${controller_image}" "${apiserver_image}" "${capi_provider_image}" "${host_provider_image}" "${runtime_sim_image}")
context="kind-${cluster_name}"
backend="${FORGE_WORKLOAD_CLUSTER_BACKEND:-capi}"
capi_version="${CAPI_VERSION:-v1.13.1}"
kamaji_capi_version="${KAMAJI_CAPI_VERSION:-v0.20.0}"
kamaji_chart_version="${KAMAJI_CHART_VERSION:-0.0.0+latest}"
cert_manager_version="${CERT_MANAGER_VERSION:-v1.21.0}"
gateway_api_version="${GATEWAY_API_VERSION:-v1.5.1}"

commands=(docker kind kubectl)
if [[ "${backend}" == "capi" ]]; then
  commands+=(curl helm)
fi
for command in "${commands[@]}"; do
  command -v "${command}" >/dev/null || {
    echo "required command is missing: ${command}" >&2
    exit 1
  }
done

apply_release_manifest() {
  local url=$1
  local apply_mode=${2:-client}
  local source rendered
  source="$(mktemp -t forge-release.XXXXXX.yaml)"
  rendered="$(mktemp -t forge-release-rendered.XXXXXX.yaml)"
  curl -fsSL "${url}" -o "${source}"
  sed -E \
    -e 's/\$\{CACPPK_DYNAMIC_INFRASTRUCTURE_CLUSTER_PATCH:=false\}/true/g' \
    -e 's/\$\{CACPPK_INFRASTRUCTURE_CLUSTERS:= \}/ForgeCluster/g' \
    -e 's/\$\{[A-Z0-9_]+:=([^}]*)\}/\1/g' \
    -e 's/,MachineWaitForVolumeDetachConsiderVolumeAttachments=true//g' \
    "${source}" >"${rendered}"
  if [[ "${apply_mode}" == "server" ]]; then
    kubectl apply --server-side --force-conflicts -f "${rendered}"
  else
    kubectl apply -f "${rendered}"
  fi
  rm -f "${source}" "${rendered}"
}

kubectl config use-context "${context}" >/dev/null

echo "loading component images into ${cluster_name}: ${images[*]}"
if ! kind load docker-image "${images[@]}" --name "${cluster_name}"; then
  echo "kind image loading is incompatible with this containerd config; using direct containerd import"
  archive="$(mktemp -t forge-image.XXXXXX.tar)"
  trap 'rm -f "${archive}"' EXIT
  docker save --output "${archive}" "${images[@]}"
  while IFS= read -r node; do
    if [[ "${node}" == *-external-load-balancer ]]; then
      continue
    fi
    docker exec -i "${node}" /usr/local/bin/ctr --namespace=k8s.io images import - <"${archive}"
  done < <(kind get nodes --name "${cluster_name}")
  rm -f "${archive}"
  trap - EXIT
fi

if [[ "${backend}" == "capi" ]]; then
  echo "installing underlay storage, cert-manager, Cluster API, and Kamaji"
  kubectl apply -f "https://raw.githubusercontent.com/rancher/local-path-provisioner/v0.0.36/deploy/local-path-storage.yaml"
  kubectl annotate storageclass local-path storageclass.kubernetes.io/is-default-class=true --overwrite
  kubectl -n local-path-storage rollout status deployment/local-path-provisioner --timeout=180s

  helm repo add jetstack https://charts.jetstack.io --force-update
  helm repo add clastix https://clastix.github.io/charts --force-update
  helm repo update jetstack clastix
  helm upgrade --install cert-manager jetstack/cert-manager \
    --namespace cert-manager --create-namespace \
    --version "${cert_manager_version}" --set crds.enabled=true --wait --timeout 5m
  apply_release_manifest "https://github.com/kubernetes-sigs/cluster-api/releases/download/${capi_version}/cluster-api-components.yaml"
  kubectl apply -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/${gateway_api_version}/standard-install.yaml"
  helm upgrade --install kamaji clastix/kamaji \
    --namespace kamaji-system --create-namespace \
    --version "${kamaji_chart_version}" --set 'resources=null' --wait --timeout 8m
  apply_release_manifest "https://github.com/clastix/cluster-api-control-plane-provider-kamaji/releases/download/${kamaji_capi_version}/control-plane-components.yaml" server
  kubectl -n capi-system rollout status deployment/capi-controller-manager --timeout=300s
  kubectl -n kamaji-system rollout status deployment/capi-kamaji-controller-manager --timeout=300s
else
  echo "installing local upstream API stubs"
  kubectl apply -f test/fixtures/upstream-crds.yaml
fi

echo "installing Forge"
kubectl apply -f config/crd/bases

crds=(
  tenants.forge.sunday.fun
  gpunodes.forge.sunday.fun
  hostclasses.forge.sunday.fun
  workloadclusters.forge.sunday.fun
  artifactstores.forge.sunday.fun
  nodepools.forge.sunday.fun
  trainingruns.forge.sunday.fun
  inferenceprofiles.forge.sunday.fun
  modeldeployments.forge.sunday.fun
  forgeclusters.infrastructure.cluster.x-k8s.io
  forgemachines.infrastructure.cluster.x-k8s.io
  forgemachinetemplates.infrastructure.cluster.x-k8s.io
  hostprovisions.infrastructure.cluster.x-k8s.io
  hostendpoints.infrastructure.cluster.x-k8s.io
)
if [[ "${backend}" == "local" ]]; then
  crds+=(trainjobs.trainer.kubeflow.org inferenceservices.serving.kserve.io llminferenceservices.serving.kserve.io inferencepools.inference.networking.k8s.io httproutes.gateway.networking.k8s.io)
fi
for crd in "${crds[@]}"; do
  kubectl wait --for=condition=Established "crd/${crd}" --timeout=90s
done

kubectl apply -k config/default
kubectl -n forge-system set image deployment/forge-controller controller="${controller_image}"
artifact_base_url="http://host.lima.internal:18081/artifacts"
if [[ "${backend}" == "local" ]]; then
  artifact_base_url="http://forge-artifacts.forge-system.svc:8080/artifacts"
fi
kubectl -n forge-system set env deployment/forge-controller FORGE_RUNTIME_IMAGE="${runtime_sim_image}" FORGE_WORKLOAD_CLUSTER_BACKEND="${backend}" FORGE_ARTIFACT_BASE_URL="${artifact_base_url}"
kubectl -n forge-system set image deployment/forge-apiserver apiserver="${apiserver_image}"
kubectl -n forge-system set image deployment/forge-capi-provider provider="${capi_provider_image}"
kubectl -n forge-system set image deployment/forge-host-provider provider="${host_provider_image}"
kubectl -n forge-system set image deployment/forge-artifacts store="${runtime_sim_image}"
kubectl -n forge-system rollout restart deployment/forge-controller deployment/forge-apiserver deployment/forge-capi-provider deployment/forge-host-provider deployment/forge-artifacts

kubectl -n forge-system rollout status deployment/forge-controller --timeout=180s
kubectl -n forge-system rollout status deployment/forge-apiserver --timeout=180s
kubectl -n forge-system rollout status deployment/forge-capi-provider --timeout=180s
kubectl -n forge-system rollout status deployment/forge-host-provider --timeout=180s
kubectl -n forge-system rollout status deployment/forge-artifacts --timeout=180s
echo "Forge is installed in underlay cluster ${cluster_name}"
