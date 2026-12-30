//! Error type shared by every hypervisor backend.

use crate::state::{VmExit, VmState};
use std::io;

/// Failure while driving a MicroVM.
#[derive(Debug, thiserror::Error)]
#[non_exhaustive]
pub enum Error {
    /// Host-side I/O failed: spawn, filesystem, VMM API transport, or `vsock` connect.
    #[error("{context}: {source}")]
    Io {
        /// What was being attempted.
        context: String,
        /// Underlying OS or protocol error.
        #[source]
        source: io::Error,
    },
    /// The VMM rejected an API request.
    #[error("vmm api {method} {path} returned {status}: {fault}")]
    Api {
        /// HTTP method.
        method: &'static str,
        /// Request path.
        path: String,
        /// HTTP status code.
        status: u16,
        /// VMM-provided fault message, or the raw body when absent.
        fault: String,
    },
    /// The VMM process exited while the VM was being created.
    #[error("vmm exited during create ({exit}): {log_tail}")]
    Exited {
        /// How the process ended.
        exit: VmExit,
        /// Last lines of `console.log` (VMM stderr and guest serial output).
        log_tail: String,
    },
    /// The operation is not allowed in the VM's current lifecycle state.
    #[error("cannot {op} a vm that is {state}")]
    InvalidState {
        /// Rejected operation.
        op: &'static str,
        /// State the VM was in.
        state: VmState,
    },
}

impl Error {
    /// Returns a `map_err` adapter wrapping an [`io::Error`] with `context`.
    pub(crate) fn io(context: impl Into<String>) -> impl FnOnce(io::Error) -> Self {
        move |source| Self::Io {
            context: context.into(),
            source,
        }
    }
}

/// Result alias for this crate.
pub type Result<T> = std::result::Result<T, Error>;
