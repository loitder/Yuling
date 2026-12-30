#!/bin/bash
# End-to-end M1.1 MicroVM boot smoke verification on Linux/KVM:
#   1. Runs `containerd-shim-yuling-v2 vm-smoke`: one sandbox through
#      create -> start (yld Pong) -> pause -> resume -> ping -> kill -> wait -> delete
#   2. Verifies JSON metrics and the lifecycle contract (PID 1 guest, SIGKILL exit)
#   3. Verifies zero leaked Firecracker processes and zero leftover sandbox/runtime directories
set -euo pipefail

BIN_DIR=${YULING_BIN_DIR:-/usr/local/bin}
DATA_DIR=${YULING_DATA_DIR:-/var/lib/yuling}

echo "[1/3] Running Rust containerd-shim-yuling-v2 vm-smoke (human summary)..."
"$BIN_DIR/containerd-shim-yuling-v2" vm-smoke --data-dir "$DATA_DIR"

echo "[2/3] Running vm-smoke --json and validating M1.1 invariants..."
"$BIN_DIR/containerd-shim-yuling-v2" vm-smoke --data-dir "$DATA_DIR" --json | python3 -c '
import json, sys
doc = json.load(sys.stdin)
assert len(doc["sandbox_id"]) == 32, doc
assert doc["guest_pid"] == 1, doc
assert doc["exit_signal"] == 9, f"kill must surface as SIGKILL exit, got {doc}"
# create = FICLONE + Firecracker spawn + pre-boot config; a byte copy would blow this budget.
assert doc["create_ms"] < 500.0, f"expected fast create, got {doc}"
print(
    "PASS: JSON smoke verified (sandbox=%s, yld=%s, create_ms=%.1f, ready_ms=%.1f, pause_resume_ms=%.1f)"
    % (doc["sandbox_id"], doc["yld_version"], doc["create_ms"], doc["ready_ms"], doc["pause_resume_ms"])
)
'

echo "[3/3] Verifying zero leaked Firecracker processes or sandbox artifacts..."
if pgrep -x firecracker >/dev/null 2>&1; then
  echo "FAIL: leftover firecracker process detected" >&2
  pgrep -af firecracker >&2
  exit 1
fi

leftover_disks=$(find "$DATA_DIR/sandboxes" -mindepth 1 -maxdepth 1 2>/dev/null | wc -l | tr -d ' ')
leftover_runs=$(find "$DATA_DIR/run/sandboxes" -mindepth 1 -maxdepth 1 2>/dev/null | wc -l | tr -d ' ')
if [[ "$leftover_disks" != "0" || "$leftover_runs" != "0" ]]; then
  echo "FAIL: leftover sandbox files found (sandboxes=$leftover_disks, run/sandboxes=$leftover_runs)" >&2
  exit 1
fi

echo "PASS: M1.1 sandbox lifecycle, vsock Ping/Pong, and zero-leak cleanup verified!"
