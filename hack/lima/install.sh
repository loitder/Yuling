#!/bin/bash
# Deploy locally cross-compiled Go (yl-master, ylet, ylctl) and Rust
# (containerd-shim-yuling-v2, yl-agent) static Linux binaries into the target Lima VM.
set -euo pipefail

instance=${1:?Lima instance name required}
bin_dir=${2:?local dist binary directory required}
dest_dir=${3:?VM destination directory required}

command -v limactl >/dev/null || { echo "Missing limactl" >&2; exit 1; }
[[ "$dest_dir" = /* ]] || { echo "LIMA_BIN_DIR must be an absolute path inside the VM" >&2; exit 1; }

bins=(yl-master ylet ylctl containerd-shim-yuling-v2 yl-agent)
for bin in "${bins[@]}"; do
  [[ -f "$bin_dir/$bin" ]] || { echo "Missing compiled binary: $bin_dir/$bin" >&2; exit 1; }
done

vm_arch=$(limactl shell --workdir=/tmp "$instance" uname -m)
[[ "$vm_arch" = "aarch64" ]] || { echo "Expected aarch64 Lima VM, got: $vm_arch" >&2; exit 1; }

stage=$(limactl shell --workdir=/tmp "$instance" mktemp -d /tmp/yuling-install.XXXXXX)
[[ "$stage" = /tmp/yuling-install.* ]] || { echo "Unexpected staging directory: $stage" >&2; exit 1; }

cleanup() {
  limactl shell --workdir=/tmp "$instance" sh -c \
    'rm -f -- "$1/yl-master" "$1/ylet" "$1/ylctl" "$1/containerd-shim-yuling-v2" "$1/yl-agent"; rmdir -- "$1"' \
    yuling-cleanup "$stage" >/dev/null 2>&1 || true
}
trap cleanup EXIT

for bin in "${bins[@]}"; do
  limactl copy "$bin_dir/$bin" "$instance:$stage/$bin"
done

limactl shell --workdir=/tmp "$instance" sudo install -d -m 0755 -- "$dest_dir"
limactl shell --workdir=/tmp "$instance" sudo install -m 0755 -- \
  "$stage/yl-master" "$stage/ylet" "$stage/ylctl" \
  "$stage/containerd-shim-yuling-v2" "$stage/yl-agent" "$dest_dir/"

limactl shell --workdir=/tmp "$instance" "$dest_dir/ylctl" version
limactl shell --workdir=/tmp "$instance" "$dest_dir/yl-master" --version
limactl shell --workdir=/tmp "$instance" "$dest_dir/ylet" --version
limactl shell --workdir=/tmp "$instance" "$dest_dir/containerd-shim-yuling-v2" --version
limactl shell --workdir=/tmp "$instance" "$dest_dir/yl-agent" --version
echo "Installed Go (yl-master, ylet, ylctl) + Rust (containerd-shim-yuling-v2, yl-agent) into $instance:$dest_dir"
