//! The `Hypervisor` and `Vm` traits every MicroVM backend implements.

use crate::error::Result;
use crate::spec::VmSpec;
use crate::state::{VmExit, VmState};
use std::future::Future;
use std::path::Path;
use tokio::net::UnixStream;

pub(crate) mod sealed {
    /// Restricts implementations to this crate so methods can be added without breakage.
    pub trait Sealed {}
}

/// A MicroVM backend (Firecracker today, a `rust-vmm` VMM later).
///
/// Sealed: only this crate implements it.
pub trait Hypervisor: sealed::Sealed + Send + Sync {
    /// The VM handle this backend produces.
    type Vm: Vm;

    /// Spawns a VMM and applies `spec`; the returned VM is [`VmState::Created`].
    ///
    /// Cancel-safe: if the future fails or is dropped, the VMM process is killed.
    ///
    /// # Errors
    ///
    /// [`Error::Io`](crate::Error::Io) on spawn or socket failure,
    /// [`Error::Exited`](crate::Error::Exited) if the VMM dies before it is configured, and
    /// [`Error::Api`](crate::Error::Api) if the VMM rejects the configuration.
    fn create(&self, spec: &VmSpec) -> impl Future<Output = Result<Self::Vm>> + Send;
}

/// A MicroVM owned by its handle: dropping the handle kills the VMM.
///
/// All methods take `&self`, so one handle can serve concurrent callers. Lifecycle methods fail
/// with [`Error::InvalidState`](crate::Error::InvalidState) before touching the VMM when the
/// current [`VmState`] does not allow them. Sealed: only this crate implements it.
pub trait Vm: sealed::Sealed + Send + Sync + 'static {
    /// Sandbox identifier from [`VmSpec::id`].
    fn id(&self) -> &str;

    /// Host PID of the VMM process, if it runs as a separate process.
    fn pid(&self) -> Option<u32>;

    /// File receiving guest serial output and VMM errors.
    fn console_log(&self) -> &Path;

    /// Current lifecycle state.
    fn state(&self) -> VmState;

    /// Runs guest vCPUs for the first time: `Created -> Running`.
    ///
    /// # Errors
    ///
    /// [`Error::InvalidState`](crate::Error::InvalidState) unless created, otherwise
    /// [`Error::Io`](crate::Error::Io) or [`Error::Api`](crate::Error::Api) from the VMM.
    fn start(&self) -> impl Future<Output = Result<()>> + Send;

    /// Pauses guest vCPUs: `Running -> Paused`.
    ///
    /// # Errors
    ///
    /// Same classes as [`Vm::start`].
    fn pause(&self) -> impl Future<Output = Result<()>> + Send;

    /// Resumes guest vCPUs: `Paused -> Running`.
    ///
    /// # Errors
    ///
    /// Same classes as [`Vm::start`].
    fn resume(&self) -> impl Future<Output = Result<()>> + Send;

    /// Opens a byte stream to `guest_port` over host-side `vsock`; requires `Running`.
    ///
    /// # Errors
    ///
    /// [`Error::InvalidState`](crate::Error::InvalidState) unless running;
    /// [`Error::Io`](crate::Error::Io) whose source kind is
    /// [`ConnectionRefused`](std::io::ErrorKind::ConnectionRefused) while nothing in the guest
    /// listens on `guest_port` yet (retryable), or another kind on socket failure.
    fn connect(&self, guest_port: u32) -> impl Future<Output = Result<UnixStream>> + Send;

    /// Kills the VMM without waiting; idempotent. Observe completion with [`Vm::wait`].
    fn kill(&self);

    /// Resolves when the VMM has exited, for any reason; any number of callers may wait.
    fn wait(&self) -> impl Future<Output = VmExit> + Send;
}
