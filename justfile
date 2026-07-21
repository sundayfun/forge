set shell := ["bash", "-euo", "pipefail", "-c"]
export GOCACHE := env("GOCACHE", "/tmp/forge-gocache")

modules := "api capi-provider controller apiserver cli host-agent host-provider runtime-sim"
controller_gen_version := "v0.21.0"
kind_cluster := env("KIND_CLUSTER_NAME", "forge-underlay")
baremetal_kind_cluster := env("BAREMETAL_KIND_CLUSTER_NAME", "forge-baremetal-sim")
kind_config := env("KIND_CONFIG", "local/config.yaml")
image := env("FORGE_IMAGE", "forge:dev")
baremetal_agent_arch := env("FORGE_BAREMETAL_AGENT_ARCH", "amd64")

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
    gofmt -w $(find api apiserver capi-provider cli controller host-agent host-provider runtime-sim -name '*.go' -type f)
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
    go build -o bin/forge-runtime-sim ./runtime-sim/cmd/forge-runtime-sim

# Build the Linux host agent and export the runtime image consumed by Lima nodes.
host-assets: image
    mkdir -p bin
    GOOS=linux GOARCH="$(go env GOARCH)" CGO_ENABLED=0 go build -o "bin/forge-host-agent-linux-$(go env GOARCH)" ./host-agent/cmd/forge-host-agent
    GOOS=linux GOARCH="$(go env GOARCH)" CGO_ENABLED=0 go build -o "bin/forge-host-helper-linux-$(go env GOARCH)" ./host-agent/cmd/forge-host-helper
    docker save --output bin/forge-runtime-image.tar {{image}}

# Cross-compile the binaries copied by the bare-metal enrollment playbook.
baremetal-agent-assets:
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
    bash scripts/workload-cluster-smoke.sh

# Build the multi-component local image.
image:
    docker build -t {{image}} .

# Create the local underlay kind cluster.
kind-up:
    KIND_CLUSTER_NAME={{kind_cluster}} KIND_CONFIG={{kind_config}} bash scripts/kind-up.sh

# Install CAPI, Kamaji, and Forge in the current underlay cluster.
kind-install: image
    KIND_CLUSTER_NAME={{kind_cluster}} FORGE_IMAGE={{image}} FORGE_WORKLOAD_CLUSTER_BACKEND=capi bash scripts/kind-install.sh

# Install the fast underlay-only simulator backend.
kind-install-local: image
    KIND_CLUSTER_NAME={{kind_cluster}} FORGE_IMAGE={{image}} FORGE_WORKLOAD_CLUSTER_BACKEND=local bash scripts/kind-install.sh

# Run the local end-to-end smoke test against an installed cluster.
kind-smoke:
    KIND_CLUSTER_NAME={{kind_cluster}} FORGE_IMAGE={{image}} bash scripts/kind-smoke.sh

# Delete the local underlay kind cluster.
kind-down:
    KIND_CLUSTER_NAME={{kind_cluster}} bash scripts/kind-down.sh

# Create, install, test, and clean up the local kind environment.
test-kind: image
    KIND_CLUSTER_NAME={{kind_cluster}} KIND_CONFIG={{kind_config}} FORGE_IMAGE={{image}} FORGE_WORKLOAD_CLUSTER_BACKEND=local bash scripts/test-kind.sh

# Validate the enrollment playbook without connecting to a host.
ansible-syntax:
    command -v ansible-playbook >/dev/null
    ansible-playbook --syntax-check -i localhost, ansible/enroll.yml -e forge_enrollment_bundle_path=/tmp/forge-enrollment.json -e forge_agent_binary=/tmp/forge-host-agent -e forge_host_helper_binary=/tmp/forge-host-helper

# Exercise the outbound mTLS agent and bare-metal lifecycle in an installed kind underlay.
test-baremetal-sim: image
    KIND_CLUSTER_NAME={{baremetal_kind_cluster}} KIND_CONFIG={{kind_config}} FORGE_IMAGE={{image}} bash scripts/test-baremetal-sim.sh

# Regenerate artifacts and fail if the working tree changes.
verify-generated: generate
    git diff --exit-code -- api/v1alpha1/zz_generated.deepcopy.go capi-provider/api/v1alpha1/zz_generated.deepcopy.go config/crd/bases
