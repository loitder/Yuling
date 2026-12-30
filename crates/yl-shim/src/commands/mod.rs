//! Operator subcommand definitions for `containerd-shim-yuling-v2`.

pub mod doctor;
pub mod serve_ext;
pub mod vm_smoke;

use clap::Args;
use std::path::PathBuf;
use yl_shim::config::DEFAULT_DATA_DIR;

/// Shared storage flags flattened into subcommands operating on the node data root.
#[derive(Args, Debug, Clone, PartialEq, Eq)]
pub struct StorageArgs {
    /// Root XFS (`reflink=1`) storage directory for templates and active sandboxes.
    #[arg(long, env = "YULING_DATA_DIR", default_value = DEFAULT_DATA_DIR)]
    pub data_dir: PathBuf,
}
