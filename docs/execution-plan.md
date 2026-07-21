# Execution plan

## Status

The initial plan was recorded on 2026-07-17. Bare-metal contracts, enrollment,
reservation, lifecycle operations, and the in-place container-runtime upgrade
were implemented by 2026-07-21. The runtime upgrade was validated on two
TencentOS NVIDIA H20 hosts without reimaging them. Product work resumes with
routable workload-cluster endpoints and real GPU add-ons.

This document is the canonical product roadmap. The
[bare-metal runtime guide](bare-metal-runtime.md) is the operational source of
truth for current host prerequisites, pinned runtime versions, safe takeover
rules, and upgrade commands.

## Objective and success criteria

Deliver one complete, sequential hardware workflow using a systemd-based Linux
NVIDIA server:

1. An operator enrolls the server once through Ansible and SSH.
2. Forge discovers its hardware and reserves the whole server for one tenant
   `NodePool`.
3. The server joins a routable workload cluster and runs a real one-GPU
   Kubeflow `TrainJob` that writes an artifact to S3-compatible storage.
4. Forge drains, resets, and releases the server without further SSH access.
5. Forge reallocates it to an inference cluster, creates a KServe Standard
   `InferenceService`, and reports a callable load-balanced endpoint.

The Forge CLI and REST API remain the primary developer interface. Application
developers must not need `kubectl` for this workflow.

## Locked decisions

- NVIDIA GPUs only; whole-server allocation only; no MIG or shared tenancy.
- Enrolled hosts run Linux with systemd. The runtime supports documented legacy
  hosts that cannot be reimaged, but does not upgrade the OS, kernel, systemd,
  system Python, or a healthy NVIDIA kernel driver in place.
- SSH is used only for initial Ansible enrollment or an explicit runtime canary.
  The installed agent uses outbound mutual TLS for later operations.
- Cleanup means Kubernetes drain coordination, `kubeadm reset`, removal of
  cluster-specific CNI/runtime state and credentials, and GPU health
  revalidation. It does not reimage the OS or control server power.
- Existing infrastructure supplies routable `Service` load-balancer addresses
  in underlay and workload clusters.
- S3-compatible configuration and credentials are isolated per tenant.
- Breaking changes to the current `v1alpha1` CRDs and CLI are acceptable.
- Pin GPU Operator `v26.3.2`, Kubeflow Trainer `v2.2.0`, KServe `v0.18.0`,
  Gateway API `v1.5.1`, and Envoy Gateway `v1.8.0` for the vertical slice.

## Implemented milestones

1. **Contracts and modules**
   - Added explicit `WorkloadCluster` and `NodePool` APIs.
   - Added independent `capi-provider`, `host-provider`, and `host-agent`
     modules at the repository root.
   - Added generated deep-copy code and CRDs for both API groups.
   - Pinned `controller-gen` v0.21.0 behind `just generate`.

2. **CCP and CAPI lifecycle**
   - Reconcile a WorkloadCluster to CAPI `Cluster`, `ForgeCluster`, and
     `KamajiControlPlane` resources.
   - Allocate host relay endpoints and expose a local admin kubeconfig.
   - Reconcile NodePools to `MachineDeployment`, `KubeadmConfigTemplate`, and
     `ForgeMachineTemplate` resources.
   - Keep Kubernetes version immutable and allow NodePool scale changes.

3. **Generic host boundary**
   - Translate bootstrap cloud-config into create-time host provisioning.
   - Implement Lima create/start/delete without exposing Lima to Cluster API.
   - Install an outbound TLS heartbeat agent and require a recent heartbeat.
   - Persist the local agent-server certificate across host-provider restarts.

4. **Workload boundary**
   - Use the CCP kubeconfig for training and model reconciliation.
   - Install Flannel and lightweight simulator API add-ons in the workload
     cluster.
   - Reconcile TrainJob, KServe, and llm-d intent alongside runnable local
     simulator workloads.

5. **Interfaces and local operations**
   - Add Chi endpoints and CLI commands for cluster CRUD, kubeconfig retrieval,
     NodePool CRUD, and scaling.
   - Pin cert-manager, CAPI, the Kamaji CAPI provider, and local-path storage;
     expose `KAMAJI_CHART_VERSION` for the official Kamaji chart channel.
   - Add a Zellij layout for the host provider, API/artifact forwards, and logs.
   - Add fast underlay simulation and real Kamaji/Lima smoke workflows.

6. **Bare-metal contracts**
   - Separate operator intent from agent-discovered `GPUNode` inventory and add
     the full bare-metal lifecycle and durable operation states.
   - Use `Pending`, `Free`, `Reserved`, `Preparing`, `Joining`, `Ready`,
     `Draining`, `Cleaning`, and `Quarantined` as explicit lifecycle phases.
   - Add `HostClass` and `ArtifactStore`, require NodePool host-class placement,
     and carry placement intent through Forge machine and host contracts.
   - Treat CPU, memory, disk, and GPU requests as minimums; combine NodePool and
     HostClass selectors, with an empty GPU model matching any NVIDIA product.
   - Ship the `lima` and `baremetal-nvidia` HostClasses and generated CRDs while
     keeping the workstation provider scoped to Lima.

7. **Bare-metal enrollment and lifecycle**
   - Add short-lived, single-use enrollment bundles, per-node mTLS identity,
     certificate renewal, and ten-second inventory/operation sync.
   - Persist identity and operation results under `/var/lib/forge-agent`, return
     at most one desired operation per sync, and replay stable operation IDs
     safely after restarts.
   - Add deterministic whole-host reservation, resumable prepare/join/cleanup
     operations, drain coordination, timeout quarantine, and acknowledged
     force detach.
   - Exclude agents after 60 seconds without sync, quarantine operations after
     a 15-minute timeout, and never return an unsafe node to `Free`
     automatically.
   - Deploy the bare-metal host provider behind a LoadBalancer Service, add the
     Linux enrollment role, and retain the separate workstation Lima mode.
   - Add an isolated kind simulator that verifies enrollment, allocation,
     cleanup, release, and reassignment through the real API and mTLS server.
   - Build checksum-pinned amd64 and arm64 container-runtime bundles, support
     guarded takeover of empty Docker/containerd installations, and configure
     containerd 2.3 with CRI and the NVIDIA runtime.
   - Report runtime and cgroup inventory, quarantine duplicate machine IDs, and
     support Kubernetes 1.36's explicit cgroup-v1 compatibility flag for hosts
     that cannot be reimaged yet.
   - Validate the runtime-only upgrade on two TencentOS 2.4 NVIDIA H20 hosts
     without replacing their OS, kernel, system Python, or healthy GPU driver.

## Remaining vertical slice

### Phase 3: Routable clusters and real GPU add-ons

- For real-GPU clusters, create dedicated load-balanced Kamaji API and
  Konnectivity Services, wait for their assigned address, and publish that
  address in the workload kubeconfig. Keep port-forward relays only for Lima.
- Vendor pinned upstream manifests and embed them in the controller image. Add
  a generation target for deterministic updates; reconciliation must use
  server-side apply and must not download manifests at runtime.
- Install NVIDIA GPU Operator, Kubeflow Trainer with the Torch distributed
  runtime, KServe Standard, Gateway API, and Envoy Gateway. Record an individual
  readiness condition for every add-on and do not mark the cluster ready until
  all required components are healthy.
- Configure Envoy's Service as `LoadBalancer` and KServe to use its Gateway.

### Phase 4: Storage, workloads, and user experience

- Add tenant-scoped artifact-store REST and CLI operations. Read credentials
  from the environment or a local credential file, write them to an underlay
  Secret, redact all responses, and copy only the referenced Secret to that
  tenant's `forge-workloads` namespace.
- Render `nvidia.com/gpu` requests and limits into Kubeflow trainer pods and
  KServe predictor containers. Remove simulator Jobs and Deployments when the
  runtime profile is real GPU, but retain them for fast local tests.
- Watch actual `TrainJob` and `InferenceService` conditions. A training image is
  responsible for reading configured S3 inputs and writing `outputURI`; Forge
  reports that URI without claiming the object was uploaded independently.
- Populate `ModelDeployment.status.url` from the real KServe route and external
  load-balancer address.
- Add or complete `forge node list/get/quarantine/restore/force-detach`, storage
  configuration, `forge train --wait`, training log retrieval, and
  `forge model deploy --wait`. Keep kubeconfig retrieval as an operator escape
  hatch rather than a required developer step.

## Failure semantics

- No matching inventory: leave `HostProvision` pending with a precise capacity
  condition; do not create partial assignments.
- Agent offline before assignment: the node is not eligible. Offline while
  assigned: mark the pool unhealthy and preserve the assignment.
- Prepare or join failure: quarantine the node and preserve evidence and
  operation output.
- Cleanup failure: block release and machine finalization until repaired or
  explicitly force-detached.
- Add-on, S3, or endpoint failure: keep the workload cluster or workload pending
  with a component-specific condition; never fall back silently to simulation.
- Secret material must never appear in CRD status, events, logs, command lines,
  or normal CLI output.

## Verification and release gates

- Unit tests cover inventory validation, matching, concurrent claims, stale
  heartbeats, operation replay, timeout/quarantine, force detach, mTLS
  enrollment and rotation, S3 isolation, and GPU resource rendering.
- `just generate`: regenerate all API code and CRDs.
- `just verify-generated`: fail if generated API and CRD artifacts are stale.
- `just test`: run every module's unit tests.
- `just build`: compile all binaries.
- `just test-kind`: run the fast underlay-only simulation suite.
- `just test-baremetal-sim`: exercise enrollment, allocation, join, cleanup,
  release, and reassignment through the real API and mTLS server.
- `just workload-smoke`: create a real CCP and one Lima overlay node after the
  CAPI underlay and Zellij processes are running.
- Add opt-in `just baremetal-smoke` as the hardware gate. It must enroll one
  host, run one-GPU CUDA/PyTorch training, verify the S3 artifact, release and
  reassign the host, deploy one-GPU KServe inference, call the external
  endpoint, and release the host again without manual SSH repair.

Before declaring the vertical slice complete, run `just fmt`, `just generate`,
`just verify-generated`, `just test`, `just build`, `just test-kind`, and
`just test-baremetal-sim`.

## Subsequent production hardening

1. Extend the existing drain and durable operation flow with stronger reset
   evidence, fencing, attestation, and failure-domain policy.
2. Add validating admission for immutable ownership and quota changes.
3. Add OIDC, tenant RBAC, network isolation tests, audit, encrypted secrets,
   metrics, alerts, backups, and upgrade testing.

## Deferred beyond the current roadmap

Redfish/IPMI power control, OS reimaging, secure erase, MIG, non-NVIDIA GPUs,
shared-host tenancy, advanced llm-d topology, production autoscaling, and
multi-node hardware acceptance are later increments.

## Resume point

Implement Phase 3 routable clusters and real GPU add-ons. Preserve the existing
agent identity, reservation, operation replay, cleanup, quarantine, and runtime
takeover invariants; the real hardware workflow depends on them.
