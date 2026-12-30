//! Hypervisor abstraction for Yuling MicroVMs, with a Firecracker driver.
//!
//! A [`Hypervisor`] turns a [`VmSpec`] into a [`Vm`] in the [`VmState::Created`] state; the
//! [`Vm`] then walks the lifecycle `Created -> Running <-> Paused -> Exited`, mirroring the
//! containerd task states. Every operation takes `&self`, so a [`Vm`] can be shared across
//! concurrent callers, and every future is cancel-safe: dropping a [`Vm`] (or an in-flight
//! [`Hypervisor::create`]) kills the VMM process. Deadlines belong to the caller, e.g.
//! `tokio::time::timeout(d, vm.start())`.

mod error;
mod firecracker;
mod hypervisor;
mod spec;
mod state;

pub use error::{Error, Result};
pub use firecracker::{FirecrackerDriver, FirecrackerVm};
pub use hypervisor::{Hypervisor, Vm};
pub use spec::{DEFAULT_BOOT_ARGS, VmSpec};
pub use state::{VmExit, VmState};

const _: () = {
    const fn assert_send_sync<T: Send + Sync>() {}
    assert_send_sync::<FirecrackerDriver>();
    assert_send_sync::<FirecrackerVm>();
    assert_send_sync::<Error>();
};
