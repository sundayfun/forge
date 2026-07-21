# Bare-Metal GPU Vertical Slice

## Status

Planned on 2026-07-17. Phase 1 contracts and Phase 2 enrollment, reservation,
and host lifecycle were completed on 2026-07-18. Resume with Phase 3 and keep
the existing Lima and fast kind workflows working throughout.

## Objective and Success Criteria

Deliver one complete, sequential hardware workflow using a single systemd-based
Linux NVIDIA server:

1. An operator enrolls the server once through Ansible and SSH.
2. Forge discovers its hardware and reserves the whole server for one tenant
   `NodePool`.
3. The server joins a routable workload cluster and runs a real one-GPU
   Kubeflow `TrainJob` that writes an artifact to S3-compatible storage.
4. Forge drains, resets, and releases the server without further SSH access.
5. Forge reallocates it to an inference cluster, creates a KServe Standard
   `InferenceService`, and reports a callable load-balanced endpoint.

The Forge CLI and REST API remain the primary developer interface; AI
developers must not need `kubectl` for this workflow.

## Locked Decisions

- NVIDIA GPUs only; whole-server allocation only; no MIG or shared tenancy.
- Enrolled hosts must run Linux with systemd; distribution-specific package
  managers are handled by the enrollment and lifecycle code.
- SSH is used only by the initial Ansible enrollment. The installed agent uses
  outbound mutual TLS for all later operations.
- Cleanup means Kubernetes drain coordination, `kubeadm reset`, removal of
  cluster-specific CNI/runtime state and credentials, and GPU health
  revalidation. It does not reimage the OS or control server power.
- Existing infrastructure supplies routable `Service` load-balancer addresses
  in underlay and workload clusters.
- S3-compatible configuration and credentials are isolated per tenant.
- Breaking changes to the current `v1alpha1` CRDs and CLI are acceptable.
- Pin GPU Operator `v26.3.2`, Kubeflow Trainer `v2.2.0`, KServe `v0.18.0`,
  Gateway API `v1.5.1`, and Envoy Gateway `v1.8.0`.

## Phase 1: Contracts and Generated Artifacts

- Redesign `GPUNode` so spec contains operator intent (`address`, enabled state,
  and placement labels), while status contains agent-discovered CPU, memory,
  disks, OS, addresses, NVIDIA GPU model/count/UUID, agent version, heartbeat,
  active operation, assignment, and lifecycle phase.
- Use these phases: `Pending`, `Free`, `Reserved`, `Preparing`, `Joining`,
  `Ready`, `Draining`, `Cleaning`, and `Quarantined`.
- Add cluster-scoped `HostClass` resources. Ship `lima` and
  `baremetal-nvidia`; each defines its driver and optional inventory selector.
- Require `NodePool.spec.hostClassRef`; interpret CPU, memory, disk, and GPU
  values as minimum requirements. Add a label selector combined with the
  `HostClass` selector. An empty GPU model matches any NVIDIA product.
- Add namespaced `ArtifactStore` with endpoint, region, bucket/prefix, and a
  credential Secret reference. Add `artifactStoreRef` to `WorkloadCluster`.
- Add selected `GPUNode`, durable operation ID, and operation state to
  `HostProvision.status` and carry `hostClassRef` through Forge machine types.
- Regenerate deep copies and CRDs with `just generate`; do not hand-edit
  generated files.

## Phase 2: Enrollment, Reservation, and Host Lifecycle

Completed on 2026-07-18, including the one-time enrollment and mTLS protocol,
Ansible role, deterministic reservation, durable operation state, drain and
cleanup handling, quarantine/force-detach semantics, in-cluster provider, and
the isolated kind lifecycle simulator.

- Add an Ansible role/playbook that validates Linux with systemd, creates a dedicated
  service account, installs the agent and systemd unit, and consumes a mode
  `0600`, short-lived, single-use enrollment bundle.
- Add `POST /v1/gpu-nodes/{name}/enrollments` and
  `forge node enrollment create NAME --output FILE`. The bundle contains the
  agent endpoint, CA, node identity, and bootstrap token; never log its secret.
- Have the agent generate its private key and submit a CSR. Exchange the token
  for a per-node certificate, then use mTLS for a 10-second sync loop. Persist
  identity and operation state under `/var/lib/forge-agent`; rotate certificates
  before expiry.
- Make sync report inventory and the last operation result and return at most
  one desired `Prepare`, `Join`, or `Cleanup` operation. Operations carry stable
  IDs and must resume safely after restarts.
- For each bare-metal `HostProvision`, select matching `Free` nodes in stable
  name order. Claim through resource-version-checked updates so concurrent
  reconcilers cannot allocate the same server.
- Mark a node unhealthy after 60 seconds without sync. Quarantine after a
  15-minute operation timeout or failed cleanup. Never return an unsafe node to
  `Free` automatically.
- On deletion, retain finalizers until cleanup succeeds. Provide an operator-only
  force-detach action requiring explicit unsafe-reuse acknowledgement; it
  unblocks deletion but leaves the node quarantined.
- Deploy the bare-metal host provider and agent API in the underlay behind a
  `LoadBalancer` Service. Keep the workstation Lima provider for local testing.

## Phase 3: Routable Clusters and Real GPU Add-ons

- For real-GPU clusters, create dedicated load-balanced Kamaji API and
  Konnectivity Services, wait for their assigned address, and publish that
  address in the workload kubeconfig. Keep port-forward relays only for Lima.
- Vendor pinned upstream manifests and embed them in the controller image; add
  a generation target for deterministic updates. Reconciliation must use
  server-side apply and must not download manifests at runtime.
- Install NVIDIA GPU Operator, Kubeflow Trainer with the Torch distributed
  runtime, KServe Standard, Gateway API, and Envoy Gateway. Record an individual
  readiness condition for every add-on and do not mark the cluster ready until
  all required components are healthy.
- Configure Envoy's Service as `LoadBalancer` and KServe to use its Gateway.

## Phase 4: Storage, Workloads, and User Experience

- Add tenant-scoped artifact-store REST and CLI operations. Read credentials
  from environment or a local credential file, write them to an underlay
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

## Failure Semantics

- No matching inventory: leave `HostProvision` pending with a precise capacity
  condition; do not create partial assignments.
- Agent offline before assignment: node is not eligible. Offline while assigned:
  mark the pool unhealthy and preserve the assignment.
- Prepare/join failure: quarantine and preserve evidence and operation output.
- Cleanup failure: block release and machine finalization until repaired or
  explicitly force-detached.
- Add-on, S3, or endpoint failure: keep the workload cluster or workload pending
  with a component-specific condition; never fall back silently to simulation.
- Secret material must never appear in CRD status, events, logs, command lines,
  or normal CLI output.

## Verification and Release Gates

- Unit tests cover inventory validation, matching, concurrent claims, stale
  heartbeats, operation replay, timeout/quarantine, force-detach, mTLS
  enrollment and rotation, S3 isolation, and GPU resource rendering.
- Add `just test-baremetal-sim`: run a fake outbound agent and fake extended
  resource device plugin in kind while exercising allocation, join, cleanup,
  release, reassignment, and the real Trainer/KServe controllers.
- Keep `just test-kind` and the Lima workload smoke test passing.
- Add opt-in `just baremetal-smoke` as the hardware gate. It must enroll one
  host; run one-GPU CUDA/PyTorch training; verify the S3 artifact; release and
  reassign the host; deploy one-GPU KServe inference; call the external endpoint;
  and release the host again without manual SSH repair.
- Before completion run `just fmt`, `just generate`, `just verify-generated`,
  `just test`, `just build`, `just test-kind`, and `just test-baremetal-sim`.

## Deferred Scope

Redfish/IPMI power control, OS reimaging, secure erase, attestation, fencing,
MIG, non-NVIDIA GPUs, shared-host tenancy, advanced llm-d topology, production
autoscaling, and multi-node hardware acceptance are later increments.

## Resume Point

Implement Phase 3 routable clusters and real GPU add-ons. Preserve the Phase 2
agent identity, reservation, operation replay, cleanup, and quarantine
invariants; the real hardware workflow depends on them.
