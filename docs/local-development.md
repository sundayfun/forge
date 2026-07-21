# Local development

## Prerequisites

- Go 1.26+
- Docker, kind, kubectl, and Helm
- Lima (`limactl`)
- `uvx` for the pinned enrollment Ansible wrapper and `sshpass` for
  password-authenticated bare-metal node initialization
- Zellij
- just, curl, jq, and `bsdtar` (libarchive)

The default underlay is `kind-forge-underlay`. Lima's `user-v2` gateway is used
as the advertised CCP address for local overlay nodes.

## Fast checks and generated code

```bash
just fmt
just generate
just test
just build
```

Never hand-edit either `zz_generated.deepcopy.go` file or files under
`config/crd/bases`. `just generate` uses controller-gen v0.21.0 for the Forge
and infrastructure API groups. `just verify-generated` checks the result.

## Real WorkloadCluster on kind + Lima

Create the underlay and install the CAPI/Kamaji stack:

```bash
just kind-up
just kind-install
```

The script pins the CAPI-side dependencies. Kamaji defaults to its official
`0.0.0+latest` edge chart; set `KAMAJI_CHART_VERSION` to another available chart
version when required.

Start the workstation processes. This builds a Linux host agent, exports the
`forge-runtime-sim:dev` image for Lima, and opens a Zellij session with the host
provider, Chi API forward, artifact forward, and logs:

```bash
just local
```

In another terminal, create a training WorkloadCluster and one Lima overlay
node, download its kubeconfig, and verify the Node:

```bash
just workload-smoke
```

The kubeconfig is written to `bin/local-dev.kubeconfig` by default.

### Manual lifecycle

With `just local` still running:

```bash
export FORGE_API=http://127.0.0.1:18080

go run ./cli/cmd/forge tenant create acme \
  --training-gpus 2 --inference-gpus 2

go run ./cli/cmd/forge cluster create acme training \
  --purpose training --kubernetes-version v1.36.2

go run ./cli/cmd/forge nodepool create acme training gpu-workers \
  --replicas 1 --cpus 4 --memory 8Gi --disk 30Gi \
  --gpus 1 --gpu-model NVIDIA-SIM --simulated-gpu

go run ./cli/cmd/forge cluster kubeconfig acme training \
  --output bin/acme-training.kubeconfig

kubectl --kubeconfig bin/acme-training.kubeconfig get nodes -o wide
```

Inspect the overlay pool from the underlay:

```bash
kubectl -n forge-acme get workloadcluster,nodepool
kubectl -n forge-acme get cluster,machinedeployment,machine
kubectl -n forge-acme get forgecluster,forgemachine,hostprovision,hostendpoint
limactl list | grep '^forge-'
```

Scale and delete through the API:

```bash
go run ./cli/cmd/forge nodepool scale acme training gpu-workers --replicas 2
go run ./cli/cmd/forge nodepool delete acme training gpu-workers
go run ./cli/cmd/forge cluster delete acme training
```

Keep `host-provider` running while using the kubeconfig: it owns the API and
Konnectivity relay processes. Provisioning is create-time cloud-init; Forge
does not SSH into Lima VMs.

## Training and inference

Both commands require a WorkloadCluster reference:

```bash
go run ./cli/cmd/forge train submit acme demo \
  --cluster training --nodes 1 --gpus-per-node 1 \
  --image forge-runtime-sim:dev --output artifact://demo

go run ./cli/cmd/forge cluster create acme inference --purpose inference
go run ./cli/cmd/forge nodepool create acme inference serving \
  --replicas 1 --gpus 1 --simulated-gpu
go run ./cli/cmd/forge profile create llm --engine LLMD \
  --runtime llm-d --image forge-runtime-sim:dev --local-simulation
go run ./cli/cmd/forge model deploy acme chat \
  --cluster inference --profile llm --model hf://forge/demo
```

The TrainJob, KServe/llm-d intent, Jobs, Deployments, and Services are created
inside the workload cluster's `forge-workloads` namespace.

## Fast simulator suite

The disposable CI-friendly path keeps all workloads in the underlay while
exercising the same explicit WorkloadCluster and NodePool API:

```bash
just test-kind
```

For a retained underlay-only installation use `just kind-install-local` and
then `just kind-smoke`.

The bare-metal lifecycle has its own isolated kind cluster and fake outbound
agent. It exercises enrollment, mTLS, allocation, operation replay, cleanup,
release, and reassignment without changing the retained underlay:

```bash
just test-baremetal-sim
```

For a supported systemd-based Linux NVIDIA host, build the agent and
checksum-pinned runtime assets, register the operator address, and initialize
the host using its SSH username and password. Forge normally uses cgroup v2,
but it also supports the explicitly deprecated Kubernetes 1.36 cgroup-v1
compatibility path for legacy hosts that cannot be reimaged yet:

```bash
just baremetal-agent-assets
forge node register gpu-01 --address 192.0.2.10 --label site=lab-a
forge node init gpu-01 --ssh-username admin
```

`node init` prompts for the SSH password without echoing it and uses the same
password for `sudo`. For automation, pass one newline-terminated password on
standard input with `--ssh-password-stdin`. To use an existing OpenSSH config,
key, or agent instead, pass `--ssh-existing-auth`; for example,
`forge node init gpu-01 --ssh-username root --ssh-existing-auth`. The password
and enrollment bundle exist only in mode-`0600` files inside a temporary
mode-`0700` directory; they are never sent to the Forge API as node data or
placed in Ansible process arguments. Use `--agent-binary`, `--helper-binary`,
and `--runtime-bundle` when selecting non-default or independently mirrored
assets. Set `FORGE_BAREMETAL_AGENT_ARCH=arm64` before the build when the target
architecture differs from the workstation default.

The runtime bundle installs Forge-owned, versioned binaries under
`/opt/forge/runtime`, with containerd exposed on the standard
`/run/containerd/containerd.sock`. It currently pins containerd 2.3.3 LTS,
runc 1.5.1, CNI plugins 1.9.1, cri-tools 1.36.0, and NVIDIA Container Toolkit
1.19.1. Kubernetes 1.36 nodes on cgroup v1 use the explicit compatibility flag.
Enrollment requires `--allow-runtime-takeover` for an empty active Docker
daemon and rejects Docker containers, an already joined kubelet, or populated
containerd namespaces instead of replacing a live runtime. Only pass
`--regenerate-machine-id` for an inspected clone whose machine identity must be
replaced; it is not a routine enrollment option.

To canary the runtime independently of the Forge API and kubelet join, use the
runtime-only playbook. It installs and validates CRI but deliberately does not
install kubelet or enroll the host agent:

```bash
hack/ansible-playbook \
  -i gpu-01, ansible/runtime-upgrade.yml \
  -e forge_host_helper_binary="$PWD/bin/forge-host-helper-linux-amd64" \
  -e forge_runtime_bundle="$PWD/bin/forge-baremetal-runtime-2.3.3-2-linux-amd64.tar.gz" \
  -e forge_allow_runtime_takeover=true
```

See [bare-metal runtime](bare-metal-runtime.md) for host preflight rules,
verified legacy-host compatibility, validation commands, and rollout policy.

The lower-level `forge node enrollment create` command and
`ansible/enroll.yml` remain available for operators that manage their own
inventory and SSH authentication.

The bundle expires after 30 minutes and is deleted locally after successful
enrollment. Subsequent lifecycle operations use outbound mTLS and do not use
SSH.

## Troubleshooting

```bash
kubectl -n forge-system get pods
kubectl -n forge-system logs deployment/forge-controller
kubectl -n forge-system logs deployment/forge-capi-provider
kubectl -n kamaji-system get pods,datastore
kubectl -n capi-system get pods
kubectl -n forge-acme describe workloadcluster training
kubectl -n forge-acme describe hostprovision
```

If a host was created before the host agent assets or certificate were ready,
delete its NodePool and allow CAPI to remove the VM before recreating the pool.
The host-provider certificate is persisted under the user's config directory at
`forge/pki`.
