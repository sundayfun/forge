# Bare-metal runtime and in-place upgrade guide

Forge installs one reproducible container-runtime bundle during SSH enrollment.
Nodes do not resolve `latest` tags or download executables during a lifecycle
operation. The workstation build downloads official release artifacts, checks
hard-coded SHA-256 digests, and packages both amd64 and arm64 layouts.

The current bundle revision is `2.3.3-2`. These pins were reviewed against
upstream releases on 2026-07-21:

| Component | Version | Purpose |
|---|---:|---|
| containerd | 2.3.3 LTS (static) | CRI runtime and standard containerd socket |
| runc | 1.5.1 | OCI runtime |
| CNI plugins | 1.9.1 | Host-side CNI executables |
| cri-tools (`crictl`) | 1.36.0 | CRI health checks and diagnostics |
| NVIDIA Container Toolkit | 1.19.1 | NVIDIA runtime and container device injection |
| Kubernetes default | 1.36.2 | Workload-cluster patch release |

The static containerd release is intentional: it avoids depending on the
target distribution's glibc version. The runtime is installed below
`/opt/forge/runtime/releases/<version>`, selected through an atomic `current`
symlink, and started by a Forge-owned `containerd.service`. `crictl` is pinned
to the Kubernetes minor version and configured for
`unix:///run/containerd/containerd.sock`.

## Host requirements and safe replacement

Enrollment requires a Debian-, RedHat-, or TencentOS-family systemd host. Modern
hosts use cgroup v2 normally. Existing cgroup v1 hosts can use the Kubernetes
1.36 compatibility path described below, so they do not need to be reimaged
first.

The repository's `hack/ansible-playbook` wrapper pins ansible-core 2.16.14 for
legacy Python 3.6 targets; this EOL controller is used only for SSH bootstrap,
while the installed agent and helper are static Go binaries. Do not replace or
upgrade the distribution's system Python in place because the package manager
may depend on it.

Kernel- and distribution-coupled prerequisites such as `conntrack`, `socat`,
`iptables`/`nftables`, `iproute`, `kmod`, and `util-linux` remain managed by the
host package manager rather than being copied as static binaries.

The bundle extracts NVIDIA's official architecture-specific RPM payload into
the versioned Forge tree with `bsdtar` and registers its library directory with
`ldconfig`; this retains the CentOS 7/glibc 2.17 build while avoiding both
distro package conflicts and the zstd payload unsupported by TencentOS 2's rpm
4.11.

The host package manager still supplies ABI libraries such as `libseccomp`,
`libcap`, and `libelf`.

It fails before replacement when the host already has a kubelet configuration,
Docker owns any containers, or existing containerd namespaces indicate live
state. `--allow-runtime-takeover` is additionally required to stop and disable
an otherwise-empty Docker service and socket. Only inspected empty legacy
containerd state is removed. Prepare then enables CRI, selects the systemd
cgroup driver, configures the NVIDIA runtime, and checks both the containerd
plugin list and the CRI endpoint.

When Forge first takes ownership, a legacy containerd config-v1/v2 file is
preserved as `config.toml.forge-legacy` and replaced with containerd 2.3's
native config-v4 defaults before Forge settings are applied.

Swap is disabled immediately and its active `/etc/fstab` entries are commented
atomically so a reboot cannot silently return the node to an unsupported state.

Kubelet 1.36 refuses cgroup v1 by default. Forge explicitly passes
`--fail-cgroupv1=false` to worker kubelets so existing systemd 219/cgroup v1
nodes can join without an OS replacement. This is a deprecated compatibility
path, not a permanent substitute for cgroup v2; a future Kubernetes version may
remove the switch. Forge does not attempt risky in-place systemd, kernel, or
operating-system upgrades.

Forge upgrades the NVIDIA Container Toolkit userspace components but
deliberately does not replace a healthy NVIDIA kernel driver during enrollment.
Driver upgrades require a separate canary, matching kernel development
packages, and a maintenance-window reboot.

The agent reports the installed runtime manifest, cgroup mode, and
`/etc/machine-id` in `GPUNode.status`. Duplicate machine IDs quarantine cloned
nodes so they cannot be allocated silently. On a clean clone, pass
`--regenerate-machine-id`; the role generates the identity once and leaves a
marker so enrollment retries remain idempotent. The role never regenerates a
machine ID merely because it detects a collision; the operator must inspect the
host and opt in.

## Validated legacy-host baseline

The runtime-only playbook was applied in place to `siu.gpu01` and `siu.gpu02`
on 2026-07-21. Both machines have TencentOS 2.4, kernel 5.4.119, systemd 219,
glibc 2.17, cgroup v1, eight NVIDIA H20-3e GPUs, and NVIDIA driver 570.158.01.
The upgrade produced an active and enabled Forge-owned containerd 2.3.3
service with CRI v1, runc 1.5.1, CNI 1.9.1, crictl 1.36.0, and NVIDIA Container
Toolkit 1.19.1. GPU discovery succeeded through both `nvidia-smi` and
`nvidia-container-cli`, and the two hosts now report distinct machine IDs.

The validation did not reimage the hosts or replace the kernel, systemd, system
Python, or NVIDIA driver. Docker contained no containers or images before the
takeover and is now disabled. Kubelet is intentionally absent after a
runtime-only upgrade; cluster join installs the pinned Kubernetes version.
Running a Kubernetes GPU pod remains the end-to-end acceptance gate when these
hosts are joined to a workload cluster.

## Build and upgrade

Build all enrollment assets with:

```bash
just baremetal-agent-assets
```

The component URLs and digests live in
`hack/build-baremetal-runtime-bundle.sh`. A version upgrade must update that
script, the runtime version used by the Justfile, CLI default, and Ansible role
default together. `forge node init` verifies the generated `.sha256` sidecar
before it requests an enrollment token or invokes Ansible. Verify both
architectures where available, run `just test` and `just build`, then enroll a
clean canary and validate `crictl info` plus an NVIDIA workload before rolling
the bundle to more nodes.

For an inspected legacy host with empty Docker/containerd state:

```bash
bin/forge node init NODE \
  --ssh-username root \
  --ssh-existing-auth \
  --allow-runtime-takeover
```

Append `--regenerate-machine-id` only when the target is a confirmed clone and
its identity must be replaced.

The runtime can also be upgraded and fully CRI-validated before the Forge
control plane is available:

```bash
hack/ansible-playbook \
  -i HOST, ansible/runtime-upgrade.yml \
  -e forge_host_helper_binary="$PWD/bin/forge-host-helper-linux-amd64" \
  -e forge_runtime_bundle="$PWD/bin/forge-baremetal-runtime-2.3.3-2-linux-amd64.tar.gz" \
  -e forge_allow_runtime_takeover=true
```

The first run transfers an approximately 119 MiB bundle. The role preflights
the host before stopping an existing runtime, installs into a versioned release
directory, atomically updates `/opt/forge/runtime/current`, migrates a legacy
containerd configuration, and starts the new service. Do not interrupt the
play while it is changing runtime ownership.

## Post-upgrade validation

Run these checks before enrolling or joining the node:

```bash
systemctl is-active containerd
systemctl is-enabled containerd
systemctl is-enabled docker || true

/opt/forge/runtime/current/bin/containerd --version
/opt/forge/runtime/current/bin/runc --version
/opt/forge/runtime/current/bin/crictl --version
/opt/forge/runtime/current/bin/crictl info >/dev/null
/opt/forge/runtime/current/bin/ctr plugins ls | awk '$1 == "io.containerd.cri.v1"'

/opt/forge/runtime/current/bin/nvidia-ctk --version
/opt/forge/runtime/current/bin/nvidia-container-cli info
nvidia-smi -L

grep -E '^(version|imports)' /etc/containerd/config.toml
cat /opt/forge/runtime/current/manifest.env
```

Expected results are an active and enabled containerd, a disabled or absent
Docker service, successful CRI information, healthy `io.containerd.cri.v1`
plugins, all expected GPUs, `version = 4` in the main containerd config, and an
import of `/etc/containerd/conf.d/*.toml`. The NVIDIA runtime drop-in is stored
under that directory.

Before a multi-node rollout, also compare `/etc/machine-id` across the proposed
hosts. Never copy a machine ID from another node. After cluster join, verify
node readiness and run a pod requesting `nvidia.com/gpu`; CRI health and
userspace GPU discovery alone do not prove the Kubernetes device-plugin path.

The prior runtime configuration is retained as
`/etc/containerd/config.toml.forge-legacy`, and older Forge releases remain
under `/opt/forge/runtime/releases`. Rollback is deliberately not automated:
drain the node, confirm kubelet is stopped and runtime state is empty, and
perform rollback only in a maintenance window after inspecting the preserved
configuration and release. Do not point the `current` symlink backward on a
node that owns running workloads.

## Upstream compatibility references

- [Kubernetes cgroup v1 maintenance-mode policy](https://kubernetes.io/blog/2024/08/14/kubernetes-1-31-moving-cgroup-v1-support-maintenance-mode/)
- [Kubelet `failCgroupV1` configuration](https://kubernetes.io/docs/reference/config-api/kubelet-config.v1beta1/)
- [containerd releases](https://github.com/containerd/containerd/releases)
- [NVIDIA Container Toolkit install guide](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html)
