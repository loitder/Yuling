#!/bin/bash
# End-to-end M0.5 smoke verification on Linux/KVM:
#   Go CLI (ylctl) -> Go Control Plane (yl-master: apiserver + master)
#     -> gRPC UDS -> Go Node Agent (ylet)
#       -> containerd Go SDK (/run/containerd/containerd.sock)
#       -> ttrpc UDS -> Rust Shim (containerd-shim-yuling-v2)
set -euo pipefail

BIN_DIR=${YULING_BIN_DIR:-/usr/local/bin}
DATA_DIR=${YULING_DATA_DIR:-/var/lib/yuling}
CONTAINERD_SOCK=${YULING_CONTAINERD_SOCKET:-/run/containerd/containerd.sock}
WORK_DIR=$(mktemp -d /tmp/yuling-m05-smoke.XXXXXX)
SHIM_SOCK="$WORK_DIR/yl-shim.sock"
NODE_SOCK="$WORK_DIR/ylet.sock"
HTTP_ADDR="127.0.0.1:18089"

shim_pid=""
node_pid=""
server_pid=""

cleanup() {
  if [[ -n "$server_pid" ]]; then kill "$server_pid" 2>/dev/null || true; wait "$server_pid" 2>/dev/null || true; fi
  if [[ -n "$node_pid" ]]; then kill "$node_pid" 2>/dev/null || true; wait "$node_pid" 2>/dev/null || true; fi
  if [[ -n "$shim_pid" ]]; then kill "$shim_pid" 2>/dev/null || true; wait "$shim_pid" 2>/dev/null || true; fi
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

echo "[1/5] Verifying standalone Rust containerd-shim-yuling-v2 doctor against XFS ($DATA_DIR)..."
"$BIN_DIR/containerd-shim-yuling-v2" doctor --data-dir "$DATA_DIR"

echo "[2/5] Starting Rust yl-shim ShimExtService ttrpc server on unix://$SHIM_SOCK..."
"$BIN_DIR/containerd-shim-yuling-v2" serve-ext \
  --data-dir "$DATA_DIR" \
  --listen-unix "$SHIM_SOCK" >"$WORK_DIR/yl-shim.log" 2>&1 &
shim_pid=$!

for _ in {1..50}; do
  [[ -S "$SHIM_SOCK" ]] && break
  sleep 0.05
done
[[ -S "$SHIM_SOCK" ]] || { cat "$WORK_DIR/yl-shim.log" >&2; echo "yl-shim ttrpc socket did not appear" >&2; exit 1; }

echo "[3/5] Starting Go ylet Node API v1 gRPC server on unix://$NODE_SOCK (containerd + ttrpc yl-shim)..."
"$BIN_DIR/ylet" \
  --data-dir "$DATA_DIR" \
  --listen "unix://$NODE_SOCK" \
  --containerd-socket "$CONTAINERD_SOCK" \
  --shim-ext-socket "unix://$SHIM_SOCK" >"$WORK_DIR/ylet.log" 2>&1 &
node_pid=$!

for _ in {1..50}; do
  [[ -S "$NODE_SOCK" ]] && break
  sleep 0.05
done
[[ -S "$NODE_SOCK" ]] || { cat "$WORK_DIR/ylet.log" >&2; echo "ylet gRPC socket did not appear" >&2; exit 1; }

echo "[4/5] Verifying Go ylctl -> Go ylet (gRPC) -> containerd + Rust yl-shim (ttrpc) via ylctl doctor..."
"$BIN_DIR/ylctl" doctor --node "unix://$NODE_SOCK"
"$BIN_DIR/ylctl" doctor --node "unix://$NODE_SOCK" --json | python3 -c '
import json, sys
doc = json.load(sys.stdin)
names = {c["name"]: c["status"] for c in doc["checks"]}
for req in ("kernel", "kvm", "storage_reflink", "userfaultfd", "network_tun", "containerd", "yl_shim"):
    assert names.get(req) == "CHECK_STATUS_PASS", (req, names)
print("PASS: All 7 host, containerd, and Rust yl-shim ttrpc checks passed!")
'

echo "[5/5] Starting Go yl-master (apiserver + master) and verifying full chain via ylctl status..."
"$BIN_DIR/yl-master" --listen "$HTTP_ADDR" --node-endpoint "unix://$NODE_SOCK" >"$WORK_DIR/yl-master.log" 2>&1 &
server_pid=$!

ready=false
for _ in {1..50}; do
  if "$BIN_DIR/ylctl" status --server "http://$HTTP_ADDR" >/dev/null 2>&1; then
    ready=true
    break
  fi
  sleep 0.05
done
[[ "$ready" = "true" ]] || { cat "$WORK_DIR/yl-master.log" >&2; echo "yl-master did not become healthy" >&2; exit 1; }

"$BIN_DIR/ylctl" status --server "http://$HTTP_ADDR"
"$BIN_DIR/ylctl" status --server "http://$HTTP_ADDR" --json | python3 -c '
import json, sys
doc = json.load(sys.stdin)
assert doc["status"] == "ok", doc
assert doc["node"]["healthy"] is True, doc
assert doc["node"]["arch"] == "aarch64", doc
print("PASS: Full M0.5 chain (ylctl -> yl-master -> Go ylet -> containerd + Rust yl-shim ttrpc) verified!")
'
