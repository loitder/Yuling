//! Implementation of `containerd-shim-yuling-v2 doctor`.

use crate::commands::StorageArgs;
use anyhow::Result;
use clap::Args;
use std::process::ExitCode;
use yl_shim::probe::{DoctorReport, run_host_checks};

/// Exit code returned when one or more required host readiness checks fail.
const EXIT_UNHEALTHY: u8 = 2;

/// Arguments for `containerd-shim-yuling-v2 doctor`.
#[derive(Args, Debug, Clone, PartialEq, Eq)]
pub struct DoctorCommand {
    #[command(flatten)]
    pub storage: StorageArgs,

    /// Emit machine-readable JSON instead of a human-readable summary table.
    #[arg(long)]
    pub json: bool,
}

/// Runs deep host readiness probes and prints either a JSON or tabular report.
pub fn doctor_execute(cmd: DoctorCommand) -> Result<ExitCode> {
    let report = run_host_checks(&cmd.storage.data_dir);
    if cmd.json {
        println!("{}", serde_json::to_string_pretty(&report)?);
    } else {
        print_human_report(&report);
    }

    if report.is_healthy() {
        Ok(ExitCode::SUCCESS)
    } else {
        Ok(ExitCode::from(EXIT_UNHEALTHY))
    }
}

fn print_human_report(report: &DoctorReport) {
    println!(
        "Yuling Shim Host Doctor (os={}, arch={}, data_dir={})",
        report.os,
        report.arch,
        report.data_dir.display()
    );
    for item in &report.checks {
        println!(
            "  [{:<4}] {:<16} {}",
            item.status.badge(),
            item.name,
            item.detail
        );
    }
}
