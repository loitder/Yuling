#!/bin/bash
# End-to-end M0 smoke verification on Linux/KVM:
#   Go CLI (ylctl) -> Go Control Plane (yl-master) -> Unix Socket -> Rust Node Engine (ylet)
set -euo pipefail

BIN_DIR=${YULING_BIN_DIR:-/usr/local/bin}
DATA_DIR=${YULING_DATA_DIR:-/var/lib/yuling}
WORK_DIR=$(mktemp -d /tmp/yuling-m0-smoke.XXXXXX)
NODE_SOCK="$WORK_DIR/ylet.sock"
HTTP_ADDR="127.0.0.1:18089"

node_pid=""
server_pid=""

cleanup() {
  if [[ -n "$server_pid" ]]; then kill "$server_pid" 2>/dev/null || true; wait "$server_pid" 2>/dev/null || true; fi
  if [[ -n "$node_pid" ]]; then kill "$node_pid" 2>/dev/null || true; wait "$node_pid" 2>/dev/null || true; fi
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

echo "[1/4] Verifying standalone Rust ylet doctor against XFS data dir ($DATA_DIR)..."
"$BIN_DIR/ylet" doctor --data-dir "$DATA_DIR"

echo "[2/4] Starting Rust ylet Node API v1 server on unix://$NODE_SOCK..."
"$BIN_DIR/ylet" serve --data-dir "$DATA_DIR" --listen-unix "$NODE_SOCK" >"$WORK_DIR/ylet.log" 2>&1 &
node_pid=$!

for _ in {1..50}; do
  [[ -S "$NODE_SOCK" ]] && break
  sleep 0.05
done
[[ -S "$NODE_SOCK" ]] || { cat "$WORK_DIR/ylet.log" >&2; echo "ylet socket did not appear" >&2; exit 1; }

echo "[3/4] Verifying Go client -> Rust ylet Unix socket RPC (ylctl doctor)..."
"$BIN_DIR/ylctl" doctor --node "unix://$NODE_SOCK"

echo "[4/4] Starting Go yl-master control plane and verifying 3-hop chain (ylctl status)..."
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
print("PASS: Go <-> Rust 3-hop control/data-plane contract verified!")
'
