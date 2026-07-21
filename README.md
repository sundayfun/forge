# Forge

Forge is an early GPU platform control plane for tenant training and inference
clusters. It manages GPU node inventory in an underlay Kubernetes cluster and
reconciles each tenant `WorkloadCluster` as a customer control plane (CCP) plus
an overlay of worker nodes and networking.

The repository is a Go workspace whose independently versionable components
live directly at the root:

- `api`: Forge Kubernetes API types and generated CRDs
- `controller`: reconcilers for tenants, clusters, capacity, training, and serving
- `apiserver`: Chi-based REST API backed by Forge resources
- `cli`: `forge` command-line client
- `capi-provider`: generic Cluster API infrastructure provider
- `host-provider`: host-side provider and Lima driver
- `host-agent`: outbound provisioned-host heartbeat agent
- `runtime-sim`: local training, artifact, predictive, and LLM simulators

Run unit tests with `just test`, regenerate API code and CRDs with
`just generate`, run the fast kind suite with `just test-kind`, exercise the
bare-metal enrollment and lifecycle simulator with `just test-baremetal-sim`,
or create a real Kamaji/Lima WorkloadCluster with `just kind-up`,
`just kind-install`, `just local`, and `just workload-smoke`.

See [the design](docs/design.md), [the execution plan](docs/execution-plan.md),
the [bare-metal implementation plan](docs/bare-metal-implementation-plan.md),
and [local development instructions](docs/local-development.md). Contributors
should also review the repository-specific [guidelines](AGENTS.md) before making
changes.
