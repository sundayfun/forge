# Repository layout

Forge is a Go workspace made up of independently versioned modules. Runtime
components live at the repository root, while repository-wide integration
tests and their fixtures live under `test/`.

```text
forge/
|-- .github/
|   `-- workflows/          GitHub Actions build, lint, and test workflows
|-- ansible/                Bare-metal enrollment and runtime-only automation
|-- api/                    Forge Kubernetes API types and generated code
|-- apiserver/              REST API server module and image
|-- capi-provider/          Forge Cluster API provider module and image
|-- cli/                    forge CLI module and image
|-- config/
|   |-- crd/bases/          Generated Forge and infrastructure CRDs
|   `-- default/            Default Kubernetes installation manifests
|-- controller/             Forge reconciler module and image
|-- docs/                   Design and development documentation
|-- hack/                   Code generation and pinned runtime-bundle tooling
|-- host-agent/             Provisioned-host agent, helper, and image
|-- host-provider/          Host lifecycle provider, endpoint relay, and image
|-- local/                  Workstation development layouts and commands
|-- test/
|   |-- baremetal/          Bare-metal lifecycle simulation and suite
|   |-- fixtures/           Test-only Kubernetes API fixtures
|   |-- kind/               kind lifecycle, installation, and smoke suite
|   |-- lib/                Purpose-specific shared test helpers
|   |-- runtime-sim/        Training, inference, and artifact simulator module
|   `-- workload/           Kamaji/Lima workload-cluster smoke test
|-- go.work                 Go workspace module list
`-- justfile                Build, test, generation, and local-development tasks
```

The bare-metal entry points are `ansible/enroll.yml` for complete agent
enrollment and `ansible/runtime-upgrade.yml` for an independent runtime canary.
`hack/build-baremetal-runtime-bundle.sh` downloads verified upstream artifacts
and produces the architecture-specific bundle consumed by both playbooks.

## Go module convention

Each component module follows the same basic shape:

```text
<module>/
|-- cmd/<executable>/       Executable wiring
|-- Dockerfile              Component-specific image build, when executable
|-- internal/               Non-public implementation packages
|-- go.mod
`-- go.sum                  Present when the module has external dependencies
```

Go unit tests remain beside the source they exercise as `*_test.go`. This is
required for idiomatic package testing and for access to module-local
`internal` packages.

## Component images

Each executable component owns its Dockerfile, image name, and `just` build
recipe. The `api` module is a library and does not produce an image.

| Component | Default image | Build recipe |
| --- | --- | --- |
| Controller | `forge-controller:dev` | `just image-controller` |
| API server | `forge-apiserver:dev` | `just image-apiserver` |
| Cluster API provider | `forge-capi-provider:dev` | `just image-capi-provider` |
| Host provider | `forge-host-provider:dev` | `just image-host-provider` |
| Host agent | `forge-host-agent:dev` | `just image-host-agent` |
| CLI | `forge-cli:dev` | `just image-cli` |
| Runtime simulator | `forge-runtime-sim:dev` | `just image-runtime-sim` |

Use `just images` to build every image. Each default can be overridden with its
corresponding environment variable, such as `FORGE_CONTROLLER_IMAGE` or
`FORGE_RUNTIME_SIM_IMAGE`.

During the early multi-module phase, every Docker builder copies the repository
root and runs Go with `GOWORK=off`. Cross-module imports therefore resolve
through the local `replace` directives in each component's `go.mod`. The final
image still contains only that component's binary or binaries. Once internal
modules are released with semantic versions, remove the local replacements and
narrow each build context to versioned module dependencies.

## Test layout

```text
test/
|-- baremetal/
|   |-- simulation.sh       Enrollment, allocation, cleanup, and reassignment
|   `-- suite.sh            Disposable kind wrapper for the simulation
|-- fixtures/
|   `-- upstream-crds.yaml  API-only Trainer, KServe, llm-d, and Gateway stubs
|-- kind/
|   |-- config.yaml         Disposable underlay cluster configuration
|   |-- up.sh               Create or select the kind cluster
|   |-- install.sh          Install Forge and the selected backend
|   |-- smoke.sh            End-to-end control-plane smoke assertions
|   |-- suite.sh            Create, install, test, and clean up
|   `-- down.sh             Delete the kind cluster
|-- lib/
|   `-- kind-cluster.sh     Shared kind lifecycle functions
|-- runtime-sim/
|   |-- cmd/                Simulator executable
|   |-- Dockerfile          Simulator-only image build
|   `-- internal/sim/       HTTP runtime and artifact-store implementation
`-- workload/
    `-- smoke.sh            Real Kamaji/Lima workload-cluster smoke test
```

The stable entry points remain the recipes in the root `justfile`, including
`just test`, `just images`, `just test-kind`, `just test-baremetal-sim`, and
`just workload-smoke`. Each executable image can also be built independently
with its `image-<component>` recipe.

## Generated and local files

- Do not edit files under `config/crd/bases/` or `zz_generated.deepcopy.go`
  manually; update API definitions and run `just generate`.
- Build output belongs in `bin/` and is not part of the source layout.
- Test-only fixtures belong under `test/fixtures/`; deployable Forge manifests
  belong under `config/`.
- Workstation-only process layouts and convenience commands belong under
  `local/`.
