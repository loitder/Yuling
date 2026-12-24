//! Implementation of `containerd-shim-yuling-v2 serve-ext`.

use crate::commands::StorageArgs;
use anyhow::{Result, bail};
use clap::Args;
use std::path::PathBuf;
use std::process::ExitCode;
use tracing::{info, warn};
use yl_shim::config::{DEFAULT_SHIM_EXT_SOCKET, DataLayout};
use yl_shim::ext_api::serve_unix;
use yl_shim::probe::{CheckStatus, run_host_checks};

/// Arguments for `containerd-shim-yuling-v2 serve-ext`.
#[derive(Args, Debug, Clone, PartialEq, Eq)]
pub struct ServeExtCommand {
    #[command(flatten)]
    pub storage: StorageArgs,

    /// Unix domain socket path for `ShimExtService` (`ttrpc`).
    #[arg(
        long,
        env = "YULING_SHIM_EXT_SOCKET",
        default_value = DEFAULT_SHIM_EXT_SOCKET
    )]
    pub listen_unix: PathBuf,

    /// Allow starting the `ttrpc` socket even if host preflight checks report failures.
    #[arg(long)]
    pub skip_preflight: bool,
}

/// Runs host preflight checks and starts the intra-node `ShimExtService` `ttrpc` server.
pub fn serve_ext_execute(cmd: ServeExtCommand) -> Result<ExitCode> {
    let layout = DataLayout::new(&cmd.storage.data_dir);
    let report = run_host_checks(layout.root());
    for item in &report.checks {
        match item.status {
            CheckStatus::Pass => {
                info!(
                    check = %item.name,
                    status = item.status.badge(),
                    detail = %item.detail,
                    "preflight check"
                );
            }
            CheckStatus::Warn | CheckStatus::Fail => {
                warn!(
                    check = %item.name,
                    status = item.status.badge(),
                    detail = %item.detail,
                    "preflight check"
                );
            }
        }
    }
    if !cmd.skip_preflight && !report.is_healthy() {
        bail!(
            "host preflight checks failed against {}; fix host capabilities or pass --skip-preflight",
            layout.root().display()
        );
    }

    serve_unix(&cmd.listen_unix, &layout)?;
    Ok(ExitCode::SUCCESS)
}
