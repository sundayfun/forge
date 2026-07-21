# Repository Guidelines

## Project Structure & Module Organization

Forge is a Go workspace composed of independently versioned modules. Kubernetes API types live in `api/`; reconcilers are in `controller/`; REST and CLI entry points are in `apiserver/` and `cli/`. Infrastructure and node lifecycle code is split among `capi-provider/`, `host-provider/`, and `host-agent/`. `test/runtime-sim/` provides local training and inference simulators.

Each executable starts under `<module>/cmd/`, with implementation code under `<module>/internal/`. Unit tests sit beside source files as `*_test.go`. Kubernetes manifests and generated CRDs are under `config/`; repository-wide test suites, fixtures, and kind configuration are in `test/`; local development assets are in `local/`; and design notes are in `docs/`.

## Build, Test, and Development Commands

- `just fmt`: run `gofmt` and tidy every module's dependencies.
- `just test`: run `go test ./...` independently in all workspace modules.
- `just build`: compile all binaries into `bin/`.
- `just images`: build the independently packaged component images.
- `just generate`: regenerate deep-copy code and CRDs with `controller-gen`.
- `just verify-generated`: fail if committed generated artifacts are stale.
- `just test-kind`: build the control-plane images and run the disposable kind smoke suite. This requires Docker, kind, kubectl, and Helm.

Use `just kind-up`, `just kind-install-local`, and `just kind-smoke` when retaining a local underlay for investigation. See `docs/local-development.md` for the full Lima/Kamaji workflow.

## Coding Style & Naming Conventions

Use standard Go formatting (tabs as emitted by `gofmt`) and idiomatic package naming: short, lowercase package names; exported identifiers in `PascalCase`; local identifiers in `camelCase`. Keep command wiring in `cmd/` and non-public implementation in `internal/`. Follow existing Kubernetes API marker and JSON-field patterns in `api/v1alpha1`.

Never hand-edit `zz_generated.deepcopy.go` or files in `config/crd/bases`; change API definitions and run `just generate` instead.

## Testing Guidelines

Tests use Go's standard `testing` package, with controller-runtime fake clients where Kubernetes state is needed. Name tests `TestBehaviorUnderCondition` and keep fixtures local to the package. Add focused unit tests for behavior changes, run `just test`, and use `just test-kind` for cross-component or reconciliation changes. No numeric coverage threshold is enforced.

## Commit & Pull Request Guidelines

History is currently small and uses brief subjects such as `Init for local testing`; use concise, imperative summaries and keep each commit focused. Pull requests should explain intent, list validation performed, link relevant issues, and call out generated manifest changes. Include logs or screenshots when CLI output or cluster behavior materially changes.
