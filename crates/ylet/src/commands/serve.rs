//! Implementation of the `ylet serve` subcommand.

use crate::commands::StorageArgs;
use anyhow::{Result, bail};
use clap::Args;
use std::path::PathBuf;
use std::process::ExitCode;
use tracing::{info, warn};
use ylet::config::{DEFAULT_NODE_SOCKET, DataLayout};
use ylet::node_api::serve_unix;
use ylet::probe::{CheckStatus, run_host_checks};

/// Arguments for `ylet serve`.
#[derive(Args, Debug, Clone, PartialEq, Eq)]
pub struct ServeCommand {
    #[command(flatten)]
    pub storage: StorageArgs,

    /// Unix domain socket path for `Node API v1`.
    #[arg(long, env = "YULING_NODE_SOCKET", default_value = DEFAULT_NODE_SOCKET)]
    pub listen_unix: PathBuf,

    /// Allow starting the API socket even if host preflight checks report failures.
    #[arg(long)]
    pub skip_preflight: bool,
}

/// Runs host preflight checks and starts the southbound `Node API v1` Unix socket server.
pub fn serve_execute(cmd: ServeCommand) -> Result<ExitCode> {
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
