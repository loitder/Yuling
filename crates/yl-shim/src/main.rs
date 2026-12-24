//! Entrypoint for `containerd-shim-yuling-v2` (`yl-shim`).
//!
//! When invoked by `containerd` (standard `shim-v2` flags such as `-namespace`, `-id`,
//! `-address`, `start`, `delete`), this binary delegates directly to `containerd-shim`.
//! Operator and diagnostic subcommands (`doctor`, `serve-ext`, `version`) are dispatched
//! via `clap` for local verification and standalone `ShimExtService` (`ttrpc`) hosting.

mod commands;

use anyhow::{Context, Result, anyhow};
use clap::{Parser, Subcommand};
use std::io::IsTerminal;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::{env, fs};
use tracing::error;
use tracing_appender::rolling::{RollingFileAppender, Rotation};
use tracing_subscriber::filter::LevelFilter;
use tracing_subscriber::layer::SubscriberExt;
use tracing_subscriber::{EnvFilter, Layer, Registry};
use yl_shim::config::RUNTIME_ID;
use yl_shim::shim_v2::run_shim_v2;

use commands::{
    doctor::{DoctorCommand, doctor_execute},
    serve_ext::{ServeExtCommand, serve_ext_execute},
};

const DEFAULT_LOG_DIR: &str = "/var/log/yuling/yl-shim";
const LOG_DIR_ENV: &str = "YL_SHIM_LOG_DIR";
const CLI_LOG_PREFIX: &str = "yl-shim.log";
const DAEMON_LOG_PREFIX: &str = "yl-shim-ext.log";

#[derive(Debug, Parser)]
#[command(
    name = "containerd-shim-yuling-v2",
    version,
    about = "Yuling containerd-shim-v2 runtime, host readiness probes, and ShimExtService (ttrpc)",
    long_about = None,
    override_usage = "containerd-shim-yuling-v2 <doctor|serve-ext|version> [OPTIONS]"
)]
struct Cli {
    #[command(subcommand)]
    command: Command,
}

impl Cli {
    fn run(self) -> Result<ExitCode> {
        match self.command {
            Command::Doctor(cmd) => doctor_execute(cmd),
            Command::ServeExt(cmd) => serve_ext_execute(cmd),
            Command::Version => {
                println!(
                    "containerd-shim-yuling-v2 {} (runtime={})",
                    env!("CARGO_PKG_VERSION"),
                    RUNTIME_ID
                );
                Ok(ExitCode::SUCCESS)
            }
        }
    }

    const fn log_mode(&self) -> LogMode {
        match self.command {
            Command::ServeExt(_) => LogMode::Daemon,
            Command::Doctor(_) | Command::Version => LogMode::Cli,
        }
    }
}

#[derive(Debug, Subcommand)]
enum Command {
    #[command(
        about = "Run deep Linux/KVM, XFS FICLONE, userfaultfd, and TUN host readiness checks"
    )]
    Doctor(DoctorCommand),

    #[command(
        name = "serve-ext",
        about = "Start the standalone ShimExtService ttrpc Unix socket server for Go ylet"
    )]
    ServeExt(ServeExtCommand),

    #[command(about = "Print containerd-shim-yuling-v2 version and runtime identifier")]
    Version,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum LogMode {
    Cli,
    Daemon,
}

impl LogMode {
    const fn default_console_filter(self) -> &'static str {
        match self {
            Self::Daemon => "info",
            Self::Cli => "warn",
        }
    }

    const fn file_prefix(self) -> &'static str {
        match self {
            Self::Daemon => DAEMON_LOG_PREFIX,
            Self::Cli => CLI_LOG_PREFIX,
        }
    }
}

fn is_operator_invocation(args: &[String]) -> bool {
    matches!(
        args.get(1).map(String::as_str),
        Some("doctor" | "serve-ext" | "version" | "--version" | "-V" | "--help" | "-h" | "help")
    )
}

fn main() -> ExitCode {
    let args: Vec<String> = env::args().collect();
    if !is_operator_invocation(&args) {
        run_shim_v2();
        return ExitCode::SUCCESS;
    }

    let cli = Cli::parse_from(args);
    if let Err(err) = init_tracing(cli.log_mode()) {
        eprintln!("containerd-shim-yuling-v2: failed to initialize tracing: {err:#}");
        return ExitCode::from(1);
    }

    match cli
        .run()
        .inspect_err(|err| error!(error = %format!("{err:#}"), "failed to run yl-shim"))
    {
        Ok(code) => code,
        Err(_) => ExitCode::from(1),
    }
}

fn init_tracing(mode: LogMode) -> Result<()> {
    let console_filter = EnvFilter::try_from_default_env()
        .unwrap_or_else(|_| EnvFilter::new(mode.default_console_filter()));
    let console_layer = tracing_subscriber::fmt::layer()
        .with_writer(std::io::stderr)
        .with_ansi(std::io::stderr().is_terminal())
        .with_filter(console_filter);

    let file_layer = open_optional_appender(mode)?.map(|appender| {
        tracing_subscriber::fmt::layer()
            .json()
            .with_ansi(false)
            .with_writer(appender)
            .with_filter(LevelFilter::DEBUG)
    });

    tracing::subscriber::set_global_default(
        Registry::default().with(console_layer).with(file_layer),
    )
    .map_err(|err| anyhow!("setting default tracing subscriber failed: {err}"))?;
    Ok(())
}

fn open_optional_appender(mode: LogMode) -> Result<Option<RollingFileAppender>> {
    let explicit_dir = env::var_os(LOG_DIR_ENV)
        .filter(|val| !val.is_empty())
        .map(PathBuf::from);

    let (log_dir, required) = match explicit_dir {
        Some(dir) => (dir, true),
        None => (PathBuf::from(DEFAULT_LOG_DIR), false),
    };

    match open_daily_appender(&log_dir, mode.file_prefix()) {
        Ok(appender) => Ok(Some(appender)),
        Err(err) if required => Err(err),
        Err(_) => Ok(None),
    }
}

fn open_daily_appender(log_dir: &Path, prefix: &str) -> Result<RollingFileAppender> {
    fs::create_dir_all(log_dir)
        .with_context(|| format!("create log directory {}", log_dir.display()))?;
    RollingFileAppender::builder()
        .rotation(Rotation::DAILY)
        .filename_prefix(prefix)
        .build(log_dir)
        .with_context(|| format!("initialize daily rolling log in {}", log_dir.display()))
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::CommandFactory;
    use yl_shim::config::{DEFAULT_DATA_DIR, DEFAULT_SHIM_EXT_SOCKET};

    #[test]
    fn clap_definition_is_valid() {
        Cli::command().debug_assert();
    }

    #[test]
    fn detects_operator_vs_containerd_shim_invocations() {
        assert!(is_operator_invocation(&[
            "containerd-shim-yuling-v2".to_owned(),
            "doctor".to_owned(),
        ]));
        assert!(is_operator_invocation(&[
            "containerd-shim-yuling-v2".to_owned(),
            "serve-ext".to_owned(),
        ]));
        assert!(is_operator_invocation(&[
            "containerd-shim-yuling-v2".to_owned(),
            "--version".to_owned(),
        ]));
        assert!(!is_operator_invocation(&[
            "containerd-shim-yuling-v2".to_owned(),
            "-namespace".to_owned(),
            "yuling".to_owned(),
            "start".to_owned(),
        ]));
        assert!(!is_operator_invocation(&[
            "containerd-shim-yuling-v2".to_owned(),
        ]));
    }

    #[test]
    fn parses_doctor_and_serve_ext_flags() {
        let cli = Cli::try_parse_from(["containerd-shim-yuling-v2", "doctor", "--json"])
            .expect("parse doctor");
        assert_eq!(cli.log_mode(), LogMode::Cli);
        match cli.command {
            Command::Doctor(cmd) => {
                assert_eq!(cmd.storage.data_dir, PathBuf::from(DEFAULT_DATA_DIR));
                assert!(cmd.json);
            }
            _ => panic!("expected doctor command"),
        }

        let serve = Cli::try_parse_from([
            "containerd-shim-yuling-v2",
            "serve-ext",
            "--data-dir",
            "/tmp/yuling-data",
            "--listen-unix",
            "/tmp/yl-shim.sock",
            "--skip-preflight",
        ])
        .expect("parse serve-ext");
        assert_eq!(serve.log_mode(), LogMode::Daemon);
        match serve.command {
            Command::ServeExt(cmd) => {
                assert_eq!(cmd.storage.data_dir, PathBuf::from("/tmp/yuling-data"));
                assert_eq!(cmd.listen_unix, PathBuf::from("/tmp/yl-shim.sock"));
                assert!(cmd.skip_preflight);
            }
            _ => panic!("expected serve-ext command"),
        }

        let defaults = Cli::try_parse_from(["containerd-shim-yuling-v2", "serve-ext"])
            .expect("parse serve-ext defaults");
        match defaults.command {
            Command::ServeExt(cmd) => {
                assert_eq!(cmd.storage.data_dir, PathBuf::from(DEFAULT_DATA_DIR));
                assert_eq!(cmd.listen_unix, PathBuf::from(DEFAULT_SHIM_EXT_SOCKET));
                assert!(!cmd.skip_preflight);
            }
            _ => panic!("expected serve-ext command"),
        }
    }
}
