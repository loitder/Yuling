//! Lifecycle tests for `FirecrackerDriver` / `FirecrackerVm` against a scripted fake Firecracker.

use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::{Duration, Instant};
use yl_vmm::{DEFAULT_BOOT_ARGS, Error, FirecrackerDriver, Hypervisor, Vm, VmSpec, VmState};

/// Fake Firecracker: logs `METHOD PATH` per request, writes its PID next to the API socket,
/// rejects `FAIL_PATH` with a 400 fault, never answers `HANG_PATH`, and exits 0 right after
/// answering `EXIT_PATH` (a guest-initiated reboot).
const MOCK: &str = r#"#!/usr/bin/env python3
import os, socket, sys, time
sock_path = sys.argv[sys.argv.index("--api-sock") + 1]
run_dir = os.path.dirname(sock_path)
open(os.path.join(run_dir, "mock.pid"), "w").write(str(os.getpid()))
srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
srv.bind(sock_path)
srv.listen(16)
while True:
    conn, _ = srv.accept()
    data = b""
    while b"\r\n\r\n" not in data:
        chunk = conn.recv(4096)
        if not chunk:
            break
        data += chunk
    head, _, body = data.partition(b"\r\n\r\n")
    lines = head.decode().split("\r\n")
    method, path, _ = lines[0].split(" ", 2)
    length = next((int(l.split(":", 1)[1]) for l in lines[1:] if l.lower().startswith("content-length:")), 0)
    while len(body) < length:
        body += conn.recv(4096)
    with open(os.path.join(run_dir, "requests.log"), "a") as f:
        f.write(f"{method} {path}\n")
    if path == "HANG_PATH":
        time.sleep(3600)
    if path == "FAIL_PATH":
        msg = b'{"fault_message":"mock rejection"}'
        conn.sendall(b"HTTP/1.1 400 Bad Request\r\nContent-Length: %d\r\n\r\n%s" % (len(msg), msg))
    elif method == "GET":
        msg = b'{"state":"Not started"}'
        conn.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s" % (len(msg), msg))
    else:
        conn.sendall(b"HTTP/1.1 204 No Content\r\n\r\n")
    conn.close()
    if path == "EXIT_PATH":
        sys.exit(0)
"#;

const CREATE_SEQUENCE: [&str; 5] = [
    "GET /",
    "PUT /machine-config",
    "PUT /boot-source",
    "PUT /drives/rootfs",
    "PUT /vsock",
];

struct Fixture {
    dir: PathBuf,
    spec: VmSpec,
}

impl Fixture {
    fn new(name: &str) -> Self {
        let dir = std::env::temp_dir().join(format!("yl-vmm-{}-{name}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).expect("create fixture dir");
        let spec = VmSpec {
            id: "0123456789abcdef0123456789abcdef".to_owned(),
            vcpus: 1,
            mem_mib: 128,
            kernel: dir.join("vmlinux"),
            boot_args: DEFAULT_BOOT_ARGS.to_owned(),
            rootfs: dir.join("rootfs.ext4"),
            run_dir: dir.join("run"),
        };
        Self { dir, spec }
    }

    fn driver(&self, script: &str) -> FirecrackerDriver {
        let bin = self.dir.join("firecracker");
        fs::write(&bin, script).expect("write fake firecracker");
        fs::set_permissions(&bin, fs::Permissions::from_mode(0o755)).expect("chmod");
        FirecrackerDriver::new(bin)
    }

    /// Fake Firecracker; pass `"-"` for behaviours that should never trigger.
    fn mock(&self, fail: &str, hang: &str, exit: &str) -> FirecrackerDriver {
        self.driver(
            &MOCK
                .replace("FAIL_PATH", fail)
                .replace("HANG_PATH", hang)
                .replace("EXIT_PATH", exit),
        )
    }

    fn requests(&self) -> Vec<String> {
        let log = fs::read_to_string(self.spec.run_dir.join("requests.log")).unwrap_or_default();
        let mut lines: Vec<String> = log.lines().map(str::to_owned).collect();
        lines.dedup(); // readiness polling may repeat `GET /`
        lines
    }

    fn mock_pid(&self) -> u32 {
        fs::read_to_string(self.spec.run_dir.join("mock.pid"))
            .expect("mock pid file")
            .parse()
            .expect("numeric pid")
    }

    fn api_sock(&self) -> PathBuf {
        self.spec.run_dir.join("firecracker.sock")
    }
}

impl Drop for Fixture {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.dir);
    }
}

/// True while `pid` is alive and not a zombie awaiting reaping.
fn is_running(pid: u32) -> bool {
    let out = Command::new("ps")
        .args(["-o", "stat=", "-p", &pid.to_string()])
        .output()
        .expect("run ps");
    let stat = String::from_utf8_lossy(&out.stdout);
    let stat = stat.trim();
    !stat.is_empty() && !stat.starts_with('Z')
}

/// Asserts the process is reaped and its API socket removed shortly after a kill was requested.
///
/// Async so the reaper task keeps running on the test runtime while we poll.
async fn assert_cleaned_up(pid: u32, api_sock: &Path) {
    let deadline = Instant::now() + Duration::from_secs(2);
    while is_running(pid) || api_sock.exists() {
        assert!(
            Instant::now() < deadline,
            "fake firecracker {pid} still running or socket left behind"
        );
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
}

#[tokio::test]
async fn full_lifecycle_maps_onto_firecracker_calls() {
    let fx = Fixture::new("lifecycle");
    let vm = fx
        .mock("-", "-", "-")
        .create(&fx.spec)
        .await
        .expect("create");
    assert_eq!(fx.requests(), CREATE_SEQUENCE);
    assert_eq!(vm.state(), VmState::Created);
    assert_eq!(vm.id(), fx.spec.id);

    let err = vm.connect(9000).await.expect_err("connect before start");
    assert!(
        matches!(err, Error::InvalidState { op: "connect", .. }),
        "{err:?}"
    );

    vm.start().await.expect("start");
    vm.pause().await.expect("pause");
    assert_eq!(vm.state(), VmState::Paused);
    vm.resume().await.expect("resume");
    assert_eq!(vm.state(), VmState::Running);
    assert_eq!(
        fx.requests()[CREATE_SEQUENCE.len()..],
        ["PUT /actions", "PATCH /vm"],
        "start, then pause and resume (deduplicated)"
    );

    let pid = vm.pid().expect("live pid");
    vm.kill();
    vm.kill(); // idempotent
    let exit = vm.wait().await;
    assert_eq!((exit.code, exit.signal), (None, Some(9)));
    assert_eq!(vm.state(), VmState::Exited(exit));
    assert_cleaned_up(pid, &fx.api_sock()).await;

    let err = vm.pause().await.expect_err("exited is terminal");
    assert!(
        matches!(err, Error::InvalidState { op: "pause", .. }),
        "{err:?}"
    );
}

#[tokio::test]
async fn guest_reboot_is_observed_as_clean_exit() {
    let fx = Fixture::new("reboot");
    let vm = fx
        .mock("-", "-", "/actions")
        .create(&fx.spec)
        .await
        .expect("create");
    vm.start().await.expect("start");
    let exit = vm.wait().await;
    assert_eq!((exit.code, exit.signal), (Some(0), None));
    assert!(!fx.api_sock().exists(), "sockets removed after exit");
}

#[tokio::test]
async fn rejected_create_step_returns_fault_and_kills_vmm() {
    let fx = Fixture::new("reject");
    let err = fx
        .mock("/vsock", "-", "-")
        .create(&fx.spec)
        .await
        .expect_err("rejected /vsock must fail create");
    match err {
        Error::Api { status, fault, .. } => {
            assert_eq!((status, fault.as_str()), (400, "mock rejection"));
        }
        other => panic!("expected Api error, got {other:?}"),
    }
    assert_cleaned_up(fx.mock_pid(), &fx.api_sock()).await;
}

#[tokio::test]
async fn cancelled_create_kills_vmm() {
    let fx = Fixture::new("cancel");
    let driver = fx.mock("-", "/boot-source", "-");
    // Drop the create future once it is stuck inside the hanging request.
    tokio::select! {
        res = driver.create(&fx.spec) => panic!("create must hang, got {res:?}"),
        () = async {
            while !fx.requests().iter().any(|r| r == "PUT /boot-source") {
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
        } => {}
    }
    assert_cleaned_up(fx.mock_pid(), &fx.api_sock()).await;
}

#[tokio::test]
async fn early_exit_reports_status_and_log_tail() {
    let fx = Fixture::new("crash");
    let driver = fx.driver("#!/bin/sh\necho 'open /dev/kvm: permission denied' >&2\nexit 17\n");
    match driver
        .create(&fx.spec)
        .await
        .expect_err("crash must fail create")
    {
        Error::Exited { exit, log_tail } => {
            assert_eq!(exit.code, Some(17));
            assert!(log_tail.contains("/dev/kvm"), "log tail {log_tail:?}");
        }
        other => panic!("expected Exited, got {other:?}"),
    }
}
