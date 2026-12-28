#!/bin/bash
# End-to-end M0.5 smoke verification on Linux/KVM:
#   1. yl-master starts with zero static node flags (ClusterService gRPC + Northbound HTTP)
#   2. Rust yl-shim (ttrpc) + Go ylet start and ylet ACTIVELY registers & heartbeats to yl-master
#   3. ylctl & HTTP /v1/nodes/{id}/doctor verify dynamic ClientPool -> Go ylet -> containerd + Rust yl-shim
#   4. Graceful ylet shutdown verifies immediate DeregisterNode cleanup
set -euo pipefail

BIN_DIR=${YULING_BIN_DIR:-/usr/local/bin}
DATA_DIR=${YULING_DATA_DIR:-/var/lib/yuling}
CONTAINERD_SOCK=${YULING_CONTAINERD_SOCKET:-/run/containerd/containerd.sock}
WORK_DIR=$(mktemp -d /tmp/yuling-m05-smoke.XXXXXX)
SHIM_SOCK="$WORK_DIR/yl-shim.sock"
NODE_GRPC_ADDR="127.0.0.1:19090"
HTTP_ADDR="127.0.0.1:18089"
CLUSTER_GRPC_ADDR="127.0.0.1:19089"
NODE_ID="yuling-dev-1"

shim_pid=""
node_pid=""
server_pid=""

cleanup() {
  if [[ -n "$node_pid" ]]; then kill "$node_pid" 2>/dev/null || true; wait "$node_pid" 2>/dev/null || true; fi
  if [[ -n "$server_pid" ]]; then kill "$server_pid" 2>/dev/null || true; wait "$server_pid" 2>/dev/null || true; fi
  if [[ -n "$shim_pid" ]]; then kill "$shim_pid" 2>/dev/null || true; wait "$shim_pid" 2>/dev/null || true; fi
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

echo "[1/6] Verifying standalone Rust containerd-shim-yuling-v2 doctor against XFS ($DATA_DIR)..."
"$BIN_DIR/containerd-shim-yuling-v2" doctor --data-dir "$DATA_DIR"

echo "[2/6] Starting Go yl-master (zero static node config; HTTP=$HTTP_ADDR, ClusterGRPC=$CLUSTER_GRPC_ADDR)..."
"$BIN_DIR/yl-master" \
  --http.addr "$HTTP_ADDR" \
  --cluster-grpc.addr "$CLUSTER_GRPC_ADDR" \
  --lease.heartbeat-interval 1s \
  --lease.node-lease-ttl 5s >"$WORK_DIR/yl-master.log" 2>&1 &
server_pid=$!

for _ in {1..50}; do
  if curl -s "http://$HTTP_ADDR/v1/nodes" >/dev/null 2>&1; then
    break
  fi
  sleep 0.05
done
curl -sf "http://$HTTP_ADDR/v1/nodes" | python3 -c '
import json, sys
doc = json.load(sys.stdin)
assert doc["nodes"] == [], doc
print("PASS: yl-master started cleanly with 0 nodes before registration")
'

echo "[3/6] Starting Rust yl-shim ShimExtService ttrpc server on unix://$SHIM_SOCK..."
"$BIN_DIR/containerd-shim-yuling-v2" serve-ext \
  --data-dir "$DATA_DIR" \
  --listen-unix "$SHIM_SOCK" >"$WORK_DIR/yl-shim.log" 2>&1 &
shim_pid=$!

for _ in {1..50}; do
  [[ -S "$SHIM_SOCK" ]] && break
  sleep 0.05
done
[[ -S "$SHIM_SOCK" ]] || { cat "$WORK_DIR/yl-shim.log" >&2; echo "yl-shim ttrpc socket did not appear" >&2; exit 1; }

echo "[4/6] Starting Go ylet ($NODE_ID on $NODE_GRPC_ADDR) with active registration & heartbeat to $CLUSTER_GRPC_ADDR..."
"$BIN_DIR/ylet" \
  --node.id "$NODE_ID" \
  --node.data-dir "$DATA_DIR" \
  --grpc.network tcp \
  --grpc.addr "$NODE_GRPC_ADDR" \
  --node.advertise-endpoint "$NODE_GRPC_ADDR" \
  --cluster.master-endpoint "$CLUSTER_GRPC_ADDR" \
  --runtime.containerd-socket "$CONTAINERD_SOCK" \
  --runtime.shim-ext-socket "unix://$SHIM_SOCK" >"$WORK_DIR/ylet.log" 2>&1 &
node_pid=$!

ready=false
for _ in {1..80}; do
  if "$BIN_DIR/ylctl" status --server "http://$HTTP_ADDR" >/dev/null 2>&1; then
    ready=true
    break
  fi
  sleep 0.05
done
[[ "$ready" = "true" ]] || {
  cat "$WORK_DIR/ylet.log" >&2
  cat "$WORK_DIR/yl-master.log" >&2
  echo "ylet did not register with yl-master" >&2
  exit 1
}

echo "[5/6] Verifying cluster status and dynamic NodeClientPool doctor (/v1/nodes/$NODE_ID/doctor)..."
"$BIN_DIR/ylctl" status --server "http://$HTTP_ADDR"
"$BIN_DIR/ylctl" status --server "http://$HTTP_ADDR" --json | python3 -c '
import json, sys
doc = json.load(sys.stdin)
assert doc["status"] == "ok", doc
assert doc["nodes_ready"] == 1 and doc["nodes_total"] == 1, doc
n = doc["nodes"][0]
assert n["node_id"] == "yuling-dev-1" and n["state"] == "ready" and n["arch"] == "aarch64", n
print("PASS: ylet self-registered and yl-master healthz reports 1/1 ready!")
'

curl -sf "http://$HTTP_ADDR/v1/nodes/$NODE_ID/doctor" | python3 -c '
import json, sys
doc = json.load(sys.stdin)
names = {c["name"]: c["status"] for c in doc["checks"]}
for req in ("kernel", "kvm", "storage_reflink", "userfaultfd", "network_tun", "containerd", "yl_shim"):
    assert names.get(req) == "CHECK_STATUS_PASS", (req, names)
print("PASS: Master ClientPool -> Go ylet -> containerd + Rust yl-shim (ttrpc) all 7 checks passed!")
'

echo "[6/6] Stopping Go ylet gracefully and verifying immediate DeregisterNode..."
kill -TERM "$node_pid"
wait "$node_pid" || true
node_pid=""

curl -sf "http://$HTTP_ADDR/v1/nodes" | python3 -c '
import json, sys
doc = json.load(sys.stdin)
assert doc["nodes"] == [], doc
print("PASS: Graceful ylet shutdown deregistered node immediately!")
'
