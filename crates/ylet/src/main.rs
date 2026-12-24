//! Entrypoint for the `ylet` Linux/KVM compute node engine.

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

use commands::{
    doctor::{DoctorCommand, doctor_execute},
    serve::{ServeCommand, serve_execute},
};

const DEFAULT_YLET_LOG_DIR: &str = "/var/log/yuling/ylet";
const LOG_DIR_ENV: &str = "YLET_LOG_DIR";
const LOG_PREFIX: &str = "ylet.log";
const DAEMON_LOG_PREFIX: &str = "ylet-daemon.log";

#[derive(Debug, Parser)]
#[command(
    name = "ylet",
    version,
    about = "Yuling Linux/KVM compute node runtime engine",
    long_about = None,
    override_usage = "ylet <command> [OPTIONS]"
)]
struct Cli {
    #[command(subcommand)]
    command: Command,
}

impl Cli {
    fn run(self) -> Result<ExitCode> {
        match self.command {
            Command::Doctor(cmd) => doctor_execute(cmd),
            Command::Serve(cmd) => serve_execute(cmd),
        }
    }

    const fn log_mode(&self) -> LogMode {
        match self.command {
            Command::Serve(_) => LogMode::Daemon,
            Command::Doctor(_) => LogMode::Cli,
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
        about = "Start the southbound Node API v1 Unix socket server for the Go control plane"
    )]
    Serve(ServeCommand),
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
            Self::Cli => LOG_PREFIX,
        }
    }
}

fn main() -> ExitCode {
    let cli = Cli::parse();
    if let Err(err) = init_tracing(cli.log_mode()) {
        eprintln!("ylet: failed to initialize tracing: {err:#}");
        return ExitCode::from(1);
    }

    match cli
        .run()
        .inspect_err(|err| error!(error = %format!("{err:#}"), "failed to run ylet"))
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
        None => (PathBuf::from(DEFAULT_YLET_LOG_DIR), false),
    };

    match open_daily_appender(&log_dir, mode.file_prefix()) {
        Ok(appender) => Ok(Some(appender)),
        Err(err) if required => Err(err),
        // Non-root users or dev hosts without `/var/log/yuling/ylet` degrade cleanly to stderr.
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
    use ylet::config::{DEFAULT_DATA_DIR, DEFAULT_NODE_SOCKET};

    #[test]
    fn clap_definition_is_valid() {
        Cli::command().debug_assert();
    }

    #[test]
    fn parses_doctor_defaults_and_flags() {
        let cli = Cli::try_parse_from(["ylet", "doctor", "--json"]).expect("parse doctor");
        assert_eq!(cli.log_mode(), LogMode::Cli);
        match cli.command {
            Command::Doctor(cmd) => {
                assert_eq!(cmd.storage.data_dir, PathBuf::from(DEFAULT_DATA_DIR));
                assert!(cmd.json);
            }
            Command::Serve(_) => panic!("expected doctor command"),
        }
    }

    #[test]
    fn parses_serve_defaults_and_overrides() {
        let cli = Cli::try_parse_from([
            "ylet",
            "serve",
            "--data-dir",
            "/tmp/yuling-data",
            "--listen-unix",
            "/tmp/ylet.sock",
            "--skip-preflight",
        ])
        .expect("parse serve");
        assert_eq!(cli.log_mode(), LogMode::Daemon);
        match cli.command {
            Command::Serve(cmd) => {
                assert_eq!(cmd.storage.data_dir, PathBuf::from("/tmp/yuling-data"));
                assert_eq!(cmd.listen_unix, PathBuf::from("/tmp/ylet.sock"));
                assert!(cmd.skip_preflight);
            }
            Command::Doctor(_) => panic!("expected serve command"),
        }

        let defaults = Cli::try_parse_from(["ylet", "serve"]).expect("parse serve defaults");
        match defaults.command {
            Command::Serve(cmd) => {
                assert_eq!(cmd.storage.data_dir, PathBuf::from(DEFAULT_DATA_DIR));
                assert_eq!(cmd.listen_unix, PathBuf::from(DEFAULT_NODE_SOCKET));
                assert!(!cmd.skip_preflight);
            }
            Command::Doctor(_) => panic!("expected serve command"),
        }
    }
}
