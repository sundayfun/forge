set shell := ["bash", "-euo", "pipefail", "-c"]
export GOCACHE := env("GOCACHE", "/tmp/forge-gocache")

modules := "api capi-provider controller apiserver cli host-agent host-provider test/runtime-sim"
controller_gen_version := "v0.21.0"
kind_cluster := env("KIND_CLUSTER_NAME", "forge-underlay")
baremetal_kind_cluster := env("BAREMETAL_KIND_CLUSTER_NAME", "forge-baremetal-sim")
kind_config := env("KIND_CONFIG", "test/kind/config.yaml")
export FORGE_CONTROLLER_IMAGE := env("FORGE_CONTROLLER_IMAGE", "forge-controller:dev")
export FORGE_APISERVER_IMAGE := env("FORGE_APISERVER_IMAGE", "forge-apiserver:dev")
export FORGE_CAPI_PROVIDER_IMAGE := env("FORGE_CAPI_PROVIDER_IMAGE", "forge-capi-provider:dev")
export FORGE_HOST_PROVIDER_IMAGE := env("FORGE_HOST_PROVIDER_IMAGE", "forge-host-provider:dev")
export FORGE_HOST_AGENT_IMAGE := env("FORGE_HOST_AGENT_IMAGE", "forge-host-agent:dev")
export FORGE_CLI_IMAGE := env("FORGE_CLI_IMAGE", "forge-cli:dev")
export FORGE_RUNTIME_SIM_IMAGE := env("FORGE_RUNTIME_SIM_IMAGE", "forge-runtime-sim:dev")
publish_image_repository := env("FORGE_IMAGE_REPOSITORY", "ghcr.io/sundayfun/forge")
publish_image_tag := env("FORGE_IMAGE_TAG", "dev")
publish_controller_image := publish_image_repository + "-controller:" + publish_image_tag
publish_apiserver_image := publish_image_repository + "-apiserver:" + publish_image_tag
publish_capi_provider_image := publish_image_repository + "-capi-provider:" + publish_image_tag
publish_host_provider_image := publish_image_repository + "-host-provider:" + publish_image_tag
publish_host_agent_image := publish_image_repository + "-host-agent:" + publish_image_tag
publish_cli_image := publish_image_repository + "-cli:" + publish_image_tag
publish_runtime_sim_image := publish_image_repository + "-runtime-sim:" + publish_image_tag
baremetal_agent_arch := env("FORGE_BAREMETAL_AGENT_ARCH", "amd64")
baremetal_runtime_version := "2.3.3-2"

default: 
    @just --list

# Regenerate deep-copy implementations and Forge CRDs from Go API markers.
generate:
    mkdir -p config/crd/bases
    go run sigs.k8s.io/controller-tools/cmd/controller-gen@{{controller_gen_version}} object:headerFile="hack/boilerplate.go.txt" paths="./api/..."
    go run sigs.k8s.io/controller-tools/cmd/controller-gen@{{controller_gen_version}} crd:crdVersions=v1 paths="./api/..." output:crd:artifacts:config=config/crd/bases
    go run sigs.k8s.io/controller-tools/cmd/controller-gen@{{controller_gen_version}} object:headerFile="hack/boilerplate.go.txt" paths="./capi-provider/api/..."
    go run sigs.k8s.io/controller-tools/cmd/controller-gen@{{controller_gen_version}} crd:crdVersions=v1 paths="./capi-provider/api/..." output:crd:artifacts:config=config/crd/bases

# Format source and normalize every component's module metadata.
fmt:
    gofmt -w $(find api apiserver capi-provider cli controller host-agent host-provider test/runtime-sim -name '*.go' -type f)
    @for module in {{modules}}; do (cd "$module" && go mod tidy); done

# Run unit tests for every independent module.
test:
    @for module in {{modules}}; do echo "==> $module"; (cd "$module" && go test ./...); done

# Build all component binaries into ./bin.
build:
    mkdir -p bin
    go build -o bin/forge-controller ./controller/cmd/forge-controller
    go build -o bin/forge-apiserver ./apiserver/cmd/forge-apiserver
    go build -o bin/forge-capi-provider ./capi-provider/cmd/forge-capi-provider
    go build -o bin/forge-host-provider ./host-provider/cmd/forge-host-provider
    go build -o bin/forge-host-agent ./host-agent/cmd/forge-host-agent
    go build -o bin/forge-host-helper ./host-agent/cmd/forge-host-helper
    go build -o bin/forge ./cli/cmd/forge
    go build -o bin/forge-runtime-sim ./test/runtime-sim/cmd/forge-runtime-sim

# Build the Linux host agent and export the simulator image consumed by Lima nodes.
host-assets: image-runtime-sim
    mkdir -p bin
    GOOS=linux GOARCH="$(go env GOARCH)" CGO_ENABLED=0 go build -o "bin/forge-host-agent-linux-$(go env GOARCH)" ./host-agent/cmd/forge-host-agent
    GOOS=linux GOARCH="$(go env GOARCH)" CGO_ENABLED=0 go build -o "bin/forge-host-helper-linux-$(go env GOARCH)" ./host-agent/cmd/forge-host-helper
    docker save --output bin/forge-runtime-image.tar {{FORGE_RUNTIME_SIM_IMAGE}}

# Download checksum-pinned upstream host runtime components and assemble one enrollment bundle.
baremetal-runtime-assets:
    bash hack/build-baremetal-runtime-bundle.sh {{baremetal_agent_arch}} "bin/forge-baremetal-runtime-{{baremetal_runtime_version}}-linux-{{baremetal_agent_arch}}.tar.gz"

# Cross-compile every asset copied by the bare-metal enrollment playbook.
baremetal-agent-assets: baremetal-runtime-assets
    mkdir -p bin
    GOOS=linux GOARCH={{baremetal_agent_arch}} CGO_ENABLED=0 go build -o "bin/forge-host-agent-linux-{{baremetal_agent_arch}}" ./host-agent/cmd/forge-host-agent
    GOOS=linux GOARCH={{baremetal_agent_arch}} CGO_ENABLED=0 go build -o "bin/forge-host-helper-linux-{{baremetal_agent_arch}}" ./host-agent/cmd/forge-host-helper

# Run the host-side Lima and endpoint provider against the current underlay context.
host-provider:
    test -x "bin/forge-host-agent-linux-$(go env GOARCH)"
    FORGE_HOST_AGENT_BINARY="$(pwd)/bin/forge-host-agent-linux-$(go env GOARCH)" FORGE_RUNTIME_IMAGE_ARCHIVE="$(pwd)/bin/forge-runtime-image.tar" go run ./host-provider/cmd/forge-host-provider

# Forward the Chi API to the workstation for the CLI.
api-forward:
    kubectl -n forge-system port-forward service/forge-apiserver 18080:8080

# Expose the underlay artifact simulator to Lima workload nodes.
artifact-forward:
    kubectl -n forge-system port-forward --address=0.0.0.0 service/forge-artifacts 18081:8080

# Follow Forge and provider logs from the underlay.
logs:
    kubectl -n forge-system logs -f -l 'app.kubernetes.io/name in (forge-controller,forge-capi-provider)' --prefix --max-log-requests=10

# Build host assets and open all long-running local processes in Zellij.
local: host-assets
    command -v zellij >/dev/null
    zellij --layout local/forge.kdl attach --create forge

# Create one real Kamaji/CAPI WorkloadCluster and one Lima-backed overlay node.
workload-smoke:
    bash test/workload/smoke.sh

# Build the controller image.
image-controller:
    docker build --file controller/Dockerfile --tag {{FORGE_CONTROLLER_IMAGE}} .

# Build the API server image.
image-apiserver:
    docker build --file apiserver/Dockerfile --tag {{FORGE_APISERVER_IMAGE}} .

# Build the Cluster API provider image.
image-capi-provider:
    docker build --file capi-provider/Dockerfile --tag {{FORGE_CAPI_PROVIDER_IMAGE}} .

# Build the host provider image.
image-host-provider:
    docker build --file host-provider/Dockerfile --tag {{FORGE_HOST_PROVIDER_IMAGE}} .

# Build the host agent image.
image-host-agent:
    docker build --file host-agent/Dockerfile --tag {{FORGE_HOST_AGENT_IMAGE}} .

# Build the CLI image.
image-cli:
    docker build --file cli/Dockerfile --tag {{FORGE_CLI_IMAGE}} .

# Build the local runtime simulator image.
image-runtime-sim:
    docker build --file test/runtime-sim/Dockerfile --tag {{FORGE_RUNTIME_SIM_IMAGE}} .

# Build the images installed into the underlay cluster.
control-plane-images: image-controller image-apiserver image-capi-provider image-host-provider image-runtime-sim

# Build every component image.
images: control-plane-images image-host-agent image-cli

# Backward-compatible alias for building every component image.
image: images

# Build and push the controller image to the configured image repository.
push-image-controller: image-controller
    docker tag "{{FORGE_CONTROLLER_IMAGE}}" "{{publish_controller_image}}"
    docker push "{{publish_controller_image}}"

# Build and push the API server image to the configured image repository.
push-image-apiserver: image-apiserver
    docker tag "{{FORGE_APISERVER_IMAGE}}" "{{publish_apiserver_image}}"
    docker push "{{publish_apiserver_image}}"

# Build and push the Cluster API provider image to the configured image repository.
push-image-capi-provider: image-capi-provider
    docker tag "{{FORGE_CAPI_PROVIDER_IMAGE}}" "{{publish_capi_provider_image}}"
    docker push "{{publish_capi_provider_image}}"

# Build and push the host provider image to the configured image repository.
push-image-host-provider: image-host-provider
    docker tag "{{FORGE_HOST_PROVIDER_IMAGE}}" "{{publish_host_provider_image}}"
    docker push "{{publish_host_provider_image}}"

# Build and push the host agent image to the configured image repository.
push-image-host-agent: image-host-agent
    docker tag "{{FORGE_HOST_AGENT_IMAGE}}" "{{publish_host_agent_image}}"
    docker push "{{publish_host_agent_image}}"

# Build and push the CLI image to the configured image repository.
push-image-cli: image-cli
    docker tag "{{FORGE_CLI_IMAGE}}" "{{publish_cli_image}}"
    docker push "{{publish_cli_image}}"

# Build and push the runtime simulator image to the configured image repository.
push-image-runtime-sim: image-runtime-sim
    docker tag "{{FORGE_RUNTIME_SIM_IMAGE}}" "{{publish_runtime_sim_image}}"
    docker push "{{publish_runtime_sim_image}}"

# Build and push every component image to the configured image repository.
push-images: push-image-controller push-image-apiserver push-image-capi-provider push-image-host-provider push-image-host-agent push-image-cli push-image-runtime-sim

# Create the local underlay kind cluster.
kind-up:
    KIND_CLUSTER_NAME={{kind_cluster}} KIND_CONFIG={{kind_config}} bash test/kind/up.sh

# Install CAPI, Kamaji, and Forge in the current underlay cluster.
kind-install: control-plane-images
    KIND_CLUSTER_NAME={{kind_cluster}} FORGE_WORKLOAD_CLUSTER_BACKEND=capi bash test/kind/install.sh

# Install the fast underlay-only simulator backend.
kind-install-local: control-plane-images
    KIND_CLUSTER_NAME={{kind_cluster}} FORGE_WORKLOAD_CLUSTER_BACKEND=local bash test/kind/install.sh

# Run the local end-to-end smoke test against an installed cluster.
kind-smoke:
    KIND_CLUSTER_NAME={{kind_cluster}} bash test/kind/smoke.sh

# Delete the local underlay kind cluster.
kind-down:
    KIND_CLUSTER_NAME={{kind_cluster}} bash test/kind/down.sh

# Create, install, test, and clean up the local kind environment.
test-kind: control-plane-images
    KIND_CLUSTER_NAME={{kind_cluster}} KIND_CONFIG={{kind_config}} FORGE_WORKLOAD_CLUSTER_BACKEND=local bash test/kind/suite.sh

# Validate the enrollment playbook without connecting to a host.
ansible-syntax:
    hack/ansible-playbook --syntax-check -i localhost, ansible/enroll.yml -e forge_enrollment_bundle_path=/tmp/forge-enrollment.json -e forge_agent_binary=/tmp/forge-host-agent -e forge_host_helper_binary=/tmp/forge-host-helper -e forge_runtime_bundle=/tmp/forge-runtime.tar.gz
    hack/ansible-playbook --syntax-check -i localhost, ansible/runtime-upgrade.yml -e forge_host_helper_binary=/tmp/forge-host-helper -e forge_runtime_bundle=/tmp/forge-runtime.tar.gz

# Exercise the outbound mTLS agent and bare-metal lifecycle in an installed kind underlay.
test-baremetal-sim: control-plane-images
    KIND_CLUSTER_NAME={{baremetal_kind_cluster}} KIND_CONFIG={{kind_config}} bash test/baremetal/suite.sh

# Regenerate artifacts and fail if the working tree changes.
verify-generated: generate
    git diff --exit-code -- api/v1alpha1/zz_generated.deepcopy.go capi-provider/api/v1alpha1/zz_generated.deepcopy.go config/crd/bases
