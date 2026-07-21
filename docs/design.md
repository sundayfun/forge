# Forge design

## Goal

Forge is a small control plane for creating tenant Kubernetes clusters for GPU
training and inference. The underlay Kubernetes cluster stores intent and runs
the hosted customer control planes. Each `WorkloadCluster` contains both its
customer control plane and its worker-node overlay.

This milestone is intentionally local-first: kind is the underlay, Kamaji hosts
the customer control plane, Cluster API owns lifecycle, and Lima supplies the
worker VMs. Cluster API only sees Forge infrastructure resources; it does not
know that the host implementation is Lima.

## Terminology

- **Underlay cluster**: the management cluster. It runs Forge, Cluster API,
  Kamaji, the Forge CAPI provider, and the Kamaji control-plane provider.
- **WorkloadCluster**: one complete customer Kubernetes cluster.
- **CCP**: the customer control plane of a WorkloadCluster, hosted in the
  underlay by Kamaji.
- **Overlay**: the WorkloadCluster worker/data plane. A WorkloadCluster contains
  its overlay and its CCP; “overlay” is not another name for WorkloadCluster.
- **NodePool**: a homogeneous overlay pool. It maps one-to-one to a Cluster API
  `MachineDeployment`.

## Repository layout

Every production component is a root-level Go module; there is no `components/`
directory. The integration-only runtime simulator is under `test/`.

| Folder | Responsibility |
| --- | --- |
| `api` | Forge API types, generated deep copies, and CRDs |
| `controller` | WorkloadCluster, NodePool, training, and serving reconciliation |
| `apiserver` | Chi REST API backed by underlay resources |
| `cli` | `forge` command-line client |
| `capi-provider` | Generic Forge Cluster API infrastructure provider |
| `host-provider` | Host-side provider and endpoint relay; Lima is its first driver |
| `host-agent` | Outbound heartbeat agent installed in provisioned hosts |
| `test/runtime-sim` | Lightweight training, artifact, KServe, and llm-d simulators used by integration suites |

The modules share `go.work` but keep separate `go.mod` files.
See [the repository layout](repository-layout.md) for the complete source and
test directory structure.

## Object graph

```text
Tenant (underlay, cluster scoped)
  `-- namespace
      `-- WorkloadCluster
          |-- CAPI Cluster
          |   |-- ForgeCluster
          |   `-- KamajiControlPlane --> Kamaji TenantControlPlane (CCP)
          |-- HostEndpoint -----------> host kubectl port-forward relays
          `-- NodePool
              `-- MachineDeployment
                  |-- KubeadmConfig
                  `-- ForgeMachine
                      `-- HostProvision --> Lima VM + outbound host agent
```

The generic provider boundary is `HostProvision`. The CAPI infrastructure
provider creates it after CAPI produces a bootstrap-data Secret. A host-side
driver consumes the bootstrap data at VM creation time. There is no SSH path.
The driver reports a stable `forge://...` provider ID and the host agent must
heartbeat before the infrastructure machine becomes ready.

Lima is a v1 driver, not part of the CAPI contract. Tart, bare metal, or another
VM system can implement the same host driver interface later.

## WorkloadCluster lifecycle

WorkloadClusters are created explicitly; creating a tenant does not create
training or inference clusters. The only supported mutations in this milestone
are create and delete. `spec.kubernetesVersion` is immutable.

For the CAPI backend, the controller:

1. Creates `ForgeCluster`, `KamajiControlPlane`, and CAPI `Cluster` resources.
2. Allocates non-conflicting host relay ports for the Kubernetes API and
   Konnectivity.
3. Waits for the Kamaji CCP and CAPI kubeconfig.
4. Copies an admin kubeconfig whose endpoint is rewritten to the local host
   relay. The original internal kubeconfig remains the controller credential.
5. Installs Flannel and API-only Trainer/KServe/llm-d simulator CRDs into the
   real workload cluster.

The relay is a development boundary: `host-provider` runs on the workstation
and owns `kubectl port-forward` processes. The kubeconfig is usable while that
process is running.

## NodePool lifecycle

A `NodePool` produces a Forge machine template, a kubeadm bootstrap template,
and one CAPI `MachineDeployment`. Scaling `spec.replicas` is supported. The
NodePool status mirrors MachineDeployment readiness and records machine,
provider-ID, and HostProvision references.

Tenant training and inference GPU quotas are evaluated independently across all
NodePools of the corresponding purpose. Workload admission also checks ready
node and GPU capacity, rather than treating a replica as an abstract underlay
GPU allocation.

## Training and inference

`TrainingRun` and `ModelDeployment` require an explicit `clusterRef`. The Forge
controller builds a client from that WorkloadCluster's CCP kubeconfig and
creates resources inside `forge-workloads` in the real workload cluster.

- Training creates Kubeflow Trainer `TrainJob` intent and a simulator `Job`.
- Predictive serving creates KServe `InferenceService` intent plus a simulator
  Deployment and Service.
- Generative serving creates KServe `LLMInferenceService` intent, an
  `InferencePool`, and an `HTTPRoute`, with an OpenAI-compatible simulator.

This proves that KServe can remain the serving API boundary for the llm-d path
without installing the full upstream data plane in the minimal local test.

Remote resources cannot use owner references to underlay objects. Forge uses
finalizers to delete them through the workload kubeconfig.

## REST API and security

The API server uses Chi. It exposes tenant, WorkloadCluster, NodePool, training,
profile, model, and kubeconfig endpoints under `/v1`. Request bodies are limited
to 1 MiB and reject unknown fields. Creates support `Idempotency-Key`.

Kubeconfig responses use `Cache-Control: no-store`; the CLI writes files with
mode `0600`. Static bearer authentication is available, but local manifests use
disabled authentication. OIDC, tenant authorization, network policy, audit,
and production secret handling remain future work.

## Non-goals

- Production-grade host reset, attestation, fencing, or quarantine
- SSH-based provisioning
- Full Kubeflow, KServe, llm-d, or Gateway API installations in the fast test
- MIG/fractional GPU scheduling or topology-aware placement
- Production availability for host relays, artifact storage, or the Kamaji
  datastore
- In-place Kubernetes upgrades
