//! Firecracker driver: composes process, API and `vsock` into the `Hypervisor` and `Vm` traits.

use super::api::Api;
use super::process::{self, Process};
use super::vsock;
use crate::error::{Error, Result};
use crate::hypervisor::{Hypervisor, Vm, sealed::Sealed};
use crate::spec::VmSpec;
use crate::state::{Lifecycle, VmExit, VmState};
use std::io;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;
use tokio::net::UnixStream;

/// Interval between API readiness probes while Firecracker starts.
const READY_POLL_INTERVAL: Duration = Duration::from_millis(5);

/// Creates Firecracker MicroVMs from one `firecracker` executable.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct FirecrackerDriver {
    bin: PathBuf,
}

impl FirecrackerDriver {
    /// Uses the `firecracker` executable at `bin`.
    #[must_use]
    pub fn new(bin: impl Into<PathBuf>) -> Self {
        Self { bin: bin.into() }
    }
}

impl Sealed for FirecrackerDriver {}

impl Hypervisor for FirecrackerDriver {
    type Vm = FirecrackerVm;

    async fn create(&self, spec: &VmSpec) -> Result<FirecrackerVm> {
        // The lifecycle is shared with the reaper via `on_exit` so it can record the exit anytime.
        let lifecycle = Arc::new(Lifecycle::new());
        let exit_lifecycle = Arc::clone(&lifecycle);
        // From here on, any error, panic or cancellation drops `process`, which kills Firecracker.
        let process =
            Process::spawn(&self.bin, spec, move |exit| exit_lifecycle.exited(exit)).await?;
        let api = Api::new(process.api_sock());
        wait_ready(&api, &lifecycle, process.console_log()).await?;
        // Pre-boot configuration; the VM stays `Created` until `start` sends `InstanceStart`.
        api.put_machine_config(spec.vcpus, spec.mem_mib).await?;
        api.put_boot_source(&spec.kernel, &spec.boot_args).await?;
        api.put_root_drive(&spec.rootfs).await?;
        api.put_vsock(process.vsock_sock()).await?;
        Ok(FirecrackerVm {
            id: spec.id.clone(),
            lifecycle,
            process,
            api,
        })
    }
}

/// A Firecracker MicroVM; dropping it kills the Firecracker process.
#[derive(Debug)]
pub struct FirecrackerVm {
    id: String,
    lifecycle: Arc<Lifecycle>,
    process: Process,
    api: Api,
}

impl Sealed for FirecrackerVm {}

impl Vm for FirecrackerVm {
    fn id(&self) -> &str {
        &self.id
    }

    fn pid(&self) -> Option<u32> {
        self.process.pid()
    }

    fn console_log(&self) -> &Path {
        self.process.console_log()
    }

    fn state(&self) -> VmState {
        self.lifecycle.state()
    }

    // Each lifecycle method builds the API future first and hands it to `transition`. Futures
    // are lazy, so the request is only sent if the transition is allowed from the current state.

    async fn start(&self) -> Result<()> {
        let call = self.api.start();
        self.lifecycle
            .transition("start", VmState::Created, VmState::Running, call)
            .await
    }

    async fn pause(&self) -> Result<()> {
        let call = self.api.pause();
        self.lifecycle
            .transition("pause", VmState::Running, VmState::Paused, call)
            .await
    }

    async fn resume(&self) -> Result<()> {
        let call = self.api.resume();
        self.lifecycle
            .transition("resume", VmState::Paused, VmState::Running, call)
            .await
    }

    async fn connect(&self, guest_port: u32) -> Result<UnixStream> {
        // A paused guest cannot accept the connection, and before `start` there is no guest at
        // all; failing fast beats a handshake that would hang until the caller's deadline.
        self.lifecycle.require("connect", VmState::Running)?;
        vsock::connect(self.process.vsock_sock(), guest_port)
            .await
            .map_err(Error::io(format!(
                "vsock connect to guest port {guest_port}"
            )))
    }

    fn kill(&self) {
        self.process.kill();
    }

    async fn wait(&self) -> VmExit {
        self.lifecycle.wait().await
    }
}

/// Waits until the API answers, failing fast if the process exits or hits a permanent error.
async fn wait_ready(api: &Api, lifecycle: &Lifecycle, console_log: &Path) -> Result<()> {
    // `biased;` checks exit first: if Firecracker already died before binding its socket, return
    // `Error::Exited` with the log tail immediately instead of probing a dead socket.
    tokio::select! {
        biased;
        exit = lifecycle.wait() => Err(Error::Exited {
            exit,
            log_tail: process::read_log_tail(console_log.to_path_buf()).await,
        }),
        res = async {
            loop {
                match api.ping().await {
                    Ok(()) => return Ok(()),
                    Err(err) if is_startup_retryable(&err) => {
                        tokio::time::sleep(READY_POLL_INTERVAL).await;
                    }
                    Err(err) => return Err(err),
                }
            }
        } => res,
    }
}

/// Errors expected while Firecracker is still binding its socket or exiting mid-probe.
///
/// Peer-close errors (`ConnectionReset`, `BrokenPipe`, `UnexpectedEof`) are retried briefly so a
/// crashing VMM can be reaped and reported as [`Error::Exited`] (with log tail) via `select!`,
/// while permanent failures (e.g. `PermissionDenied`, [`Error::Api`]) fail immediately.
fn is_startup_retryable(err: &Error) -> bool {
    matches!(
        err,
        Error::Io { source, .. }
            if matches!(
                source.kind(),
                io::ErrorKind::NotFound
                    | io::ErrorKind::ConnectionRefused
                    | io::ErrorKind::ConnectionReset
                    | io::ErrorKind::BrokenPipe
                    | io::ErrorKind::UnexpectedEof
            )
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;
    use std::sync::atomic::{AtomicUsize, Ordering};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::UnixListener;

    #[tokio::test]
    async fn wait_ready_fails_fast_on_permanent_api_error() {
        static SEQ: AtomicUsize = AtomicUsize::new(0);
        let dir = std::env::temp_dir().join(format!(
            "yl-vmm-driver-wait-ready-{}-{}",
            std::process::id(),
            SEQ.fetch_add(1, Ordering::Relaxed)
        ));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).expect("create test dir");

        let sock = dir.join("firecracker.sock");
        let listener = UnixListener::bind(&sock).expect("bind fake api sock");
        let server = tokio::spawn(async move {
            let (mut conn, _) = listener.accept().await.expect("accept");
            let mut req = [0_u8; 256];
            let _ = conn.read(&mut req).await;
            let body = br#"{"fault_message":"internal failure"}"#;
            let reply = format!(
                "HTTP/1.1 500 Internal Server Error\r\nContent-Length: {}\r\n\r\n",
                body.len()
            );
            conn.write_all(reply.as_bytes()).await.expect("write head");
            conn.write_all(body).await.expect("write body");
        });

        let api = Api::new(&sock);
        let lifecycle = Lifecycle::new();
        let err = tokio::time::timeout(
            Duration::from_secs(1),
            wait_ready(&api, &lifecycle, &dir.join("console.log")),
        )
        .await
        .expect("must not hang on permanent API error")
        .expect_err("500 must fail");
        assert!(
            matches!(err, Error::Api { status: 500, .. }),
            "expected Error::Api(500), got {err:?}"
        );

        server.await.expect("server task");
        let _ = fs::remove_dir_all(&dir);
    }
}
