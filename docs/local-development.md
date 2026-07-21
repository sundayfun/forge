# Local development

## Prerequisites

- Go 1.26+
- Docker, kind, kubectl, and Helm
- Lima (`limactl`)
- Ansible (`ansible-playbook`) and `sshpass` for password-authenticated
  bare-metal node initialization
- Zellij
- just, curl, and jq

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
  --purpose training --kubernetes-version v1.36.1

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

For a systemd-based Linux NVIDIA host, build the agent assets, register the
operator address, and initialize the host using its SSH username and password:

```bash
just baremetal-agent-assets
forge node register gpu-01 --address 192.0.2.10 --label site=lab-a
forge node init gpu-01 --ssh-username admin
```

`node init` prompts for the SSH password without echoing it and uses the same
password for `sudo`. For automation, pass one newline-terminated password on
standard input with `--ssh-password-stdin`. The password and enrollment bundle
exist only in mode-`0600` files inside a temporary mode-`0700` directory; they
are never sent to the Forge API as node data or placed in Ansible process
arguments. Use `--agent-binary` and `--helper-binary` when the target's Linux
architecture differs from the workstation default.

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
