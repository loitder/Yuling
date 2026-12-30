//! Host-side client for the guest `yld` control protocol over a VM's `vsock`.

use anyhow::{Context, Result, bail};
use std::time::Duration;
use yl_proto::{
    DEFAULT_VSOCK_PORT, GuestEvent, GuestRequest, MAX_CONTROL_FRAME_BYTES, MAX_EVENT_FRAME_BYTES,
    read_frame_async, write_frame_async,
};
use yl_vmm::{Vm, VmState};

/// Pause between readiness probes while the guest boots.
const READY_RETRY_INTERVAL: Duration = Duration::from_millis(10);
/// Bound on one readiness probe, so a stalled attempt is retried instead of blocking forever.
const READY_ATTEMPT_TIMEOUT: Duration = Duration::from_secs(1);

/// Identity reported by `yld` in its `Pong`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct GuestInfo {
    /// Semantic version of `yld`.
    pub version: String,
    /// Guest PID of `yld` (`1` when it runs as init).
    pub pid: u32,
}

/// Sends one `Ping` on a fresh `vsock` stream and returns the `Pong`.
///
/// # Errors
///
/// Fails if the VM is not running, the connection or framing fails, or `yld` answers with
/// anything other than `Pong`.
pub async fn ping<V: Vm>(vm: &V) -> Result<GuestInfo> {
    // One request per stream: `yld` serves each vsock connection independently.
    let mut stream = vm.connect(DEFAULT_VSOCK_PORT).await?;
    write_frame_async(&mut stream, &GuestRequest::Ping, MAX_CONTROL_FRAME_BYTES).await?;
    match read_frame_async(&mut stream, MAX_EVENT_FRAME_BYTES).await? {
        GuestEvent::Pong { version, pid } => Ok(GuestInfo { version, pid }),
        other => bail!("unexpected guest reply to Ping: {other:?}"),
    }
}

/// Pings until `yld` answers, retrying for as long as the VM keeps running.
///
/// Never gives up on its own while the VM runs; bound it with `tokio::time::timeout`.
///
/// # Errors
///
/// Fails with the last probe error once the VM leaves [`VmState::Running`].
pub async fn wait_ready<V: Vm>(vm: &V) -> Result<GuestInfo> {
    loop {
        // During early boot an attempt can fail in several ways (connection refused before the
        // guest listens, EOF mid-frame) or stall; all of them mean "try again".
        let attempt = tokio::time::timeout(READY_ATTEMPT_TIMEOUT, ping(vm))
            .await
            .unwrap_or_else(|_| Err(anyhow::anyhow!("ping attempt timed out")));
        match attempt {
            Ok(info) => return Ok(info),
            Err(err) if vm.state() == VmState::Running => {
                tracing::debug!(vm = vm.id(), error = %err, "guest not ready yet");
                tokio::time::sleep(READY_RETRY_INTERVAL).await;
            }
            // The VM exited or was paused: retrying cannot succeed, so report the last error.
            Err(err) => {
                return Err(err)
                    .with_context(|| format!("guest never became ready; vm is {}", vm.state()));
            }
        }
    }
}
