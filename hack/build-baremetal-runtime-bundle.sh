#!/usr/bin/env bash

set -euo pipefail

arch="${1:-amd64}"
output="${2:-bin/forge-baremetal-runtime-linux-${arch}.tar.gz}"

containerd_version=2.3.3
runc_version=1.5.1
cni_version=1.9.1
crictl_version=1.36.0
nvidia_toolkit_version=1.19.1

case "${arch}" in
  amd64)
    containerd_sha256=34d418fbea898a7787edb869c17b7d3c56d3314d42226032dd6f0e62cfdd18a5
    runc_sha256=177df879d50c913eb205e898d5c1c05a18f574053c0ce5524c471208eaf06f6f
    cni_sha256=b98f74a0f8522f0a83867178729c1aa70f2158f90c45a2ca8fa791db1c76b303
    crictl_sha256=83855e114566a8a8c44c548d515670f51de3a5e1da8b2effb59870e2f10c25a3
    nvidia_rpm_sha256=a4f4bc75fc401f7d0b9bbbe1c581de7210961f07a6312ad6e494ded74d4f396d
    nvidia_rpm_arch=x86_64
    ;;
  arm64)
    containerd_sha256=2618fbdbf55e26897f03b4d01b78e66d6746865d19ca72469b2675c4a62e5322
    runc_sha256=ca70e7dbd6616ca782a59b5d3ac86909123fdaa9fa3f89dcf29051c70eee7ce9
    cni_sha256=56171987d3947707c3563db2f4001bccaf50fd63468611b9f3cbecb1375ee7ec
    crictl_sha256=68328594ccf780a80ae2b092d9f6ce484eec7cf540c275242e8fd954bfd95332
    nvidia_rpm_sha256=d438ad3d552cefc1d5c229fcd5a0e6f23dba07fa4e689284aa022edfde961b13
    nvidia_rpm_arch=aarch64
    ;;
  *)
    echo "unsupported bare-metal runtime architecture: ${arch}" >&2
    exit 1
    ;;
esac

workdir="$(mktemp -d "${TMPDIR:-/tmp}/forge-runtime-bundle.XXXXXX")"
trap 'rm -rf "${workdir}"' EXIT
download_dir="${workdir}/downloads"
root="${workdir}/root"
mkdir -p "${download_dir}" "${root}/bin" "${root}/cni" "${root}/nvidia"

if ! command -v bsdtar >/dev/null 2>&1; then
  echo "bsdtar from libarchive is required to extract the portable NVIDIA userspace payload" >&2
  exit 1
fi

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

download() {
  local url="$1"
  local expected="$2"
  local destination="$3"
  curl --fail --http1.1 --location --retry 8 --retry-all-errors --retry-delay 2 --silent --show-error --output "${destination}" "${url}"
  local actual
  actual="$(sha256 "${destination}")"
  if [[ "${actual}" != "${expected}" ]]; then
    echo "checksum mismatch for ${url}: got ${actual}, want ${expected}" >&2
    exit 1
  fi
}

containerd_archive="${download_dir}/containerd.tar.gz"
runc_binary="${download_dir}/runc"
cni_archive="${download_dir}/cni.tgz"
crictl_archive="${download_dir}/crictl.tar.gz"
nvidia_rpm_archive="${download_dir}/nvidia-rpm.tar.gz"

download "https://github.com/containerd/containerd/releases/download/v${containerd_version}/containerd-static-${containerd_version}-linux-${arch}.tar.gz" "${containerd_sha256}" "${containerd_archive}"
download "https://github.com/opencontainers/runc/releases/download/v${runc_version}/runc.${arch}" "${runc_sha256}" "${runc_binary}"
download "https://github.com/containernetworking/plugins/releases/download/v${cni_version}/cni-plugins-linux-${arch}-v${cni_version}.tgz" "${cni_sha256}" "${cni_archive}"
download "https://github.com/kubernetes-sigs/cri-tools/releases/download/v${crictl_version}/crictl-v${crictl_version}-linux-${arch}.tar.gz" "${crictl_sha256}" "${crictl_archive}"
download "https://github.com/NVIDIA/nvidia-container-toolkit/releases/download/v${nvidia_toolkit_version}/nvidia-container-toolkit_${nvidia_toolkit_version}_rpm_${nvidia_rpm_arch}.tar.gz" "${nvidia_rpm_sha256}" "${nvidia_rpm_archive}"

tar -xzf "${containerd_archive}" -C "${root}"
install -m 0755 "${runc_binary}" "${root}/bin/runc"
tar -xzf "${cni_archive}" -C "${root}/cni"
tar -xzf "${crictl_archive}" -C "${root}/bin" crictl

rpm_root="${workdir}/nvidia-rpm"
mkdir -p "${rpm_root}"
tar -xzf "${nvidia_rpm_archive}" -C "${rpm_root}"

extract_rpm_package() {
  local search_root="$1"
  local pattern="$2"
  local source
  source="$(find "${search_root}" -type f -name "${pattern}" -print -quit)"
  if [[ -z "${source}" ]]; then
    echo "package ${pattern} was not found in the NVIDIA toolkit bundle" >&2
    exit 1
  fi
  bsdtar -xf "${source}" -C "${root}/nvidia"
}

extract_rpm_package "${rpm_root}" "libnvidia-container1-${nvidia_toolkit_version}-1.*.rpm"
extract_rpm_package "${rpm_root}" "libnvidia-container-tools-${nvidia_toolkit_version}-1.*.rpm"
extract_rpm_package "${rpm_root}" "nvidia-container-toolkit-base-${nvidia_toolkit_version}-1.*.rpm"
extract_rpm_package "${rpm_root}" "nvidia-container-toolkit-${nvidia_toolkit_version}-1.*.rpm"

printf '%s\n' \
  '{' \
  "  \"architecture\": \"${arch}\"," \
  "  \"containerdVersion\": \"${containerd_version}\"," \
  "  \"runcVersion\": \"${runc_version}\"," \
  "  \"cniPluginsVersion\": \"${cni_version}\"," \
  "  \"criToolsVersion\": \"${crictl_version}\"," \
  "  \"nvidiaContainerToolkitVersion\": \"${nvidia_toolkit_version}\"," \
  '  "bundleRevision": 2' \
  '}' >"${root}/manifest.json"

mkdir -p "$(dirname "${output}")"
bundle="${workdir}/bundle.tar.gz"
tar -czf "${bundle}" -C "${root}" .
install -m 0644 "${bundle}" "${output}"
sha256 "${output}" >"${output}.sha256"
echo "built ${output}"
