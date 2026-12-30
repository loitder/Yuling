#!/bin/bash
# Idempotently provision M1.1 runtime assets inside the ARM64 Lima VM:
#   1. /var/lib/yuling/bin/{firecracker,jailer} (pinned Firecracker release + SHA256)
#   2. /var/lib/yuling/kernels/vmlinux-arm64     (pinned Firecracker CI 6.1 kernel + SHA256)
#   3. /var/lib/yuling/templates/base-m1/rootfs.ext4 (rootless mkfs.ext4 -d with yld + static busybox)
set -euo pipefail

BIN_DIR=${YULING_BIN_DIR:-/usr/local/bin}
DATA_DIR=${YULING_DATA_DIR:-/var/lib/yuling}

FIRECRACKER_VERSION="v1.12.0"
FIRECRACKER_URL="https://github.com/firecracker-microvm/firecracker/releases/download/${FIRECRACKER_VERSION}/firecracker-${FIRECRACKER_VERSION}-aarch64.tgz"
FIRECRACKER_SHA256="55f3e76c6a16128e91aea1d2ed3d436f5d4e2e9547bfdd226ce570a89cd48921"

KERNEL_VERSION="vmlinux-6.1.128"
KERNEL_URL="https://s3.amazonaws.com/spec.ccfc.min/firecracker-ci/v1.12/aarch64/${KERNEL_VERSION}"
KERNEL_SHA256="cb1291c66bca75bc11cb9c8357fcef9965bb1786dffcb42a60923c3e0e49f319"

ROOTFS_SIZE_MB=${YULING_ROOTFS_SIZE_MB:-32}
TEMPLATE_DIR="${DATA_DIR}/templates/base-m1"
TEMPLATE_ROOTFS="${TEMPLATE_DIR}/rootfs.ext4"

arch=$(uname -m)
[[ "$arch" = "aarch64" ]] || { echo "Expected aarch64 Linux host, got: $arch" >&2; exit 1; }
[[ -x "${BIN_DIR}/yld" ]] || { echo "Missing ${BIN_DIR}/yld; run 'make lima-install' first" >&2; exit 1; }
[[ -x /usr/bin/busybox ]] || { echo "Missing /usr/bin/busybox" >&2; exit 1; }

if ldd /usr/bin/busybox >/dev/null 2>&1; then
  echo "Expected statically linked /usr/bin/busybox" >&2
  exit 1
fi

WORK_DIR=$(mktemp -d /tmp/yuling-m1-assets.XXXXXX)
cleanup() {
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

mkdir -p "${DATA_DIR}/bin" "${DATA_DIR}/kernels" "${TEMPLATE_DIR}"

# ------------------------------------------------------------------------------
# 1. Firecracker & Jailer binaries (pinned release + SHA256)
# ------------------------------------------------------------------------------
fc_bin="${DATA_DIR}/bin/firecracker"
jailer_bin="${DATA_DIR}/bin/jailer"
want_fc_ver="${FIRECRACKER_VERSION#v}"

need_fc=true
if [[ -x "$fc_bin" && -x "$jailer_bin" ]]; then
  if "$fc_bin" --version 2>/dev/null | grep -q "Firecracker v${want_fc_ver}"; then
    need_fc=false
    echo "[1/3] Firecracker ${FIRECRACKER_VERSION} already installed at ${fc_bin}"
  fi
fi

if [[ "$need_fc" = "true" ]]; then
  echo "[1/3] Downloading Firecracker ${FIRECRACKER_VERSION} (aarch64)..."
  fc_tgz="${WORK_DIR}/firecracker.tgz"
  curl -fSL --retry 3 --retry-delay 2 -o "$fc_tgz" "$FIRECRACKER_URL"
  echo "${FIRECRACKER_SHA256}  ${fc_tgz}" | sha256sum -c -

  tar -xzf "$fc_tgz" -C "$WORK_DIR"
  extracted_dir="${WORK_DIR}/release-${FIRECRACKER_VERSION}-aarch64"
  install -m 0755 "${extracted_dir}/firecracker-${FIRECRACKER_VERSION}-aarch64" "${fc_bin}.tmp"
  install -m 0755 "${extracted_dir}/jailer-${FIRECRACKER_VERSION}-aarch64" "${jailer_bin}.tmp"
  mv -f "${fc_bin}.tmp" "$fc_bin"
  mv -f "${jailer_bin}.tmp" "$jailer_bin"
fi

# ------------------------------------------------------------------------------
# 2. Official Firecracker ARM64 Guest Kernel (pinned + SHA256)
# ------------------------------------------------------------------------------
kernel_dst="${DATA_DIR}/kernels/vmlinux-arm64"
need_kernel=true
if [[ -f "$kernel_dst" && "$KERNEL_SHA256" != "TBD" ]]; then
  if echo "${KERNEL_SHA256}  ${kernel_dst}" | sha256sum -c --status - 2>/dev/null; then
    need_kernel=false
    echo "[2/3] Kernel ${KERNEL_VERSION} already verified at ${kernel_dst}"
  fi
fi

if [[ "$need_kernel" = "true" ]]; then
  echo "[2/3] Downloading Firecracker ARM64 kernel ${KERNEL_VERSION}..."
  kernel_tmp="${DATA_DIR}/kernels/.vmlinux-arm64.tmp.$$"
  curl -fSL --retry 3 --retry-delay 2 -o "$kernel_tmp" "$KERNEL_URL"
  if [[ "$KERNEL_SHA256" != "TBD" ]]; then
    echo "${KERNEL_SHA256}  ${kernel_tmp}" | sha256sum -c -
  fi
  chmod 0444 "$kernel_tmp"
  mv -f "$kernel_tmp" "$kernel_dst"
fi

# ------------------------------------------------------------------------------
# 3. Rootless minimal ext4 rootfs template (yld as /sbin/init + static busybox)
# ------------------------------------------------------------------------------
echo "[3/3] Building minimal ${ROOTFS_SIZE_MB}MiB ext4 template at ${TEMPLATE_ROOTFS}..."
stage="${WORK_DIR}/rootfs"
mkdir -p \
  "${stage}/sbin" \
  "${stage}/bin" \
  "${stage}/usr/bin" \
  "${stage}/proc" \
  "${stage}/sys" \
  "${stage}/dev" \
  "${stage}/dev/pts" \
  "${stage}/run" \
  "${stage}/tmp" \
  "${stage}/etc" \
  "${stage}/root" \
  "${stage}/var" \
  "${stage}/sys/fs/cgroup"

chmod 1777 "${stage}/tmp"
install -m 0755 "${BIN_DIR}/yld" "${stage}/sbin/init"
install -m 0755 /usr/bin/busybox "${stage}/bin/busybox"

applets=(
  sh ash ls cat echo sleep ps id env pwd mkdir rm cp mv touch
  head tail grep wc uname mount umount ip ping kill true false
  dd chmod chown ln stat sync date
)
for app in "${applets[@]}"; do
  ln -sf busybox "${stage}/bin/${app}"
done

cat >"${stage}/etc/passwd" <<'EOF'
root:x:0:0:root:/root:/bin/sh
EOF
cat >"${stage}/etc/group" <<'EOF'
root:x:0:
EOF
cat >"${stage}/etc/hostname" <<'EOF'
yuling-sandbox
EOF

tmp_img="${TEMPLATE_DIR}/.rootfs.ext4.tmp.$$"
rm -f "$tmp_img"
truncate -s "${ROOTFS_SIZE_MB}M" "$tmp_img"
/usr/sbin/mkfs.ext4 -q -F -d "$stage" -L yuling-root "$tmp_img"
chmod 0444 "$tmp_img"
mv -f "$tmp_img" "$TEMPLATE_ROOTFS"

echo "=== M1.1 runtime assets ready ==="
"${fc_bin}" --version | head -n 1
ls -lh "${fc_bin}" "${jailer_bin}" "${kernel_dst}" "${TEMPLATE_ROOTFS}"
