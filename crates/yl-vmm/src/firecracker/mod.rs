//! Firecracker backend: process supervision, REST configuration, and hybrid `vsock`.

mod api;
mod driver;
mod http;
mod process;
mod vsock;

pub use driver::{FirecrackerDriver, FirecrackerVm};
