# Execution plan

## Implemented milestone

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
   - Add `HostClass` and `ArtifactStore`, require NodePool host-class placement,
     and carry placement intent through Forge machine and host contracts.
   - Ship the `lima` and `baremetal-nvidia` HostClasses and generated CRDs while
     keeping the workstation provider scoped to Lima.

7. **Bare-metal enrollment and lifecycle**
   - Add short-lived, single-use enrollment bundles, per-node mTLS identity,
     certificate renewal, and ten-second inventory/operation sync.
   - Add deterministic whole-host reservation, resumable prepare/join/cleanup
     operations, drain coordination, timeout quarantine, and acknowledged
     force detach.
   - Deploy the bare-metal host provider behind a LoadBalancer Service, add the
     Ubuntu enrollment role, and retain the separate workstation Lima mode.
   - Add an isolated kind simulator that verifies enrollment, allocation,
     cleanup, release, and reassignment through the real API and mTLS server.

## Verification gates

- `just generate`: regenerate all API code and CRDs.
- `just test`: run every module's unit tests.
- `just build`: compile all binaries.
- `just test-kind`: run the fast underlay-only simulation suite.
- `just test-baremetal-sim`: run the outbound-agent bare-metal lifecycle suite.
- `just workload-smoke`: create a real CCP and one Lima overlay node after the
  CAPI underlay and Zellij processes are running.

## Next production increments

The agreed next milestone is the
[bare-metal GPU vertical slice](bare-metal-implementation-plan.md). Its phases,
failure semantics, version pins, and release gates are the source of truth for
resuming implementation. Phases 1 and 2 are complete; resume with Phase 3
routable cluster endpoints and pinned real-GPU add-ons.

1. Replace host port-forward relays with durable routed or load-balanced CCP
   endpoints.
2. Add host reset evidence, fencing, attestation, drain, failure domains, and
   durable retry operation IDs.
3. Replace simulator CRDs with a pinned and tested Kubeflow/KServe/llm-d
   compatibility set.
4. Add validating admission for immutable ownership and quota changes.
5. Add OIDC, tenant RBAC, network isolation tests, audit, encrypted secrets,
   metrics, alerts, backups, and upgrade testing.
