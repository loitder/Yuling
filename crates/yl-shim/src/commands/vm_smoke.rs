//! Implementation of `containerd-shim-yuling-v2 vm-smoke`: one sandbox through its full lifecycle.

use crate::commands::StorageArgs;
use anyhow::{Context, Result, anyhow, bail};
use clap::Args;
use serde::Serialize;
use std::fs::{self, File};
use std::io::Read;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};
use tokio::time::timeout;
use yl_proto::SandboxId;
use yl_shim::config::DataLayout;
use yl_shim::guest::GuestInfo;
use yl_shim::sandbox::{CreateRequest, Logs, Sandbox};
use yl_vmm::{FirecrackerDriver, FirecrackerVm};

/// Arguments for `containerd-shim-yuling-v2 vm-smoke`.
#[derive(Args, Debug, Clone, PartialEq, Eq)]
pub struct VmSmokeCommand {
    #[command(flatten)]
    pub storage: StorageArgs,

    /// Path to the Firecracker executable (defaults to `<data-dir>/bin/firecracker`).
    #[arg(long)]
    pub firecracker: Option<PathBuf>,

    /// Path to the uncompressed guest Linux kernel (defaults to `<data-dir>/kernels/vmlinux-arm64`).
    #[arg(long)]
    pub kernel: Option<PathBuf>,

    /// Path to the read-only ext4 rootfs template (defaults to `<data-dir>/templates/base-m1/rootfs.ext4`).
    #[arg(long)]
    pub template: Option<PathBuf>,

    /// Number of vCPUs allocated to the smoke-test MicroVM.
    #[arg(long, default_value_t = 1)]
    pub vcpu: u8,

    /// Guest RAM allocated to the smoke-test MicroVM in MiB.
    #[arg(long, default_value_t = 128)]
    pub mem_mib: u32,

    /// Per-step time limit in seconds (create, start until `yld` answers, pause, resume, ping).
    #[arg(long, default_value_t = 5)]
    pub timeout_secs: u64,

    /// Preserve per-sandbox runtime logs under `<data-dir>/run/sandboxes/<id>` after exit.
    #[arg(long)]
    pub keep_logs: bool,

    /// Emit machine-readable JSON output.
    #[arg(long)]
    pub json: bool,
}

#[derive(Serialize)]
struct SmokeReport {
    sandbox_id: String,
    yld_version: String,
    guest_pid: u32,
    create_ms: f64,
    ready_ms: f64,
    pause_resume_ms: f64,
    shutdown_ms: f64,
    exit_signal: Option<i32>,
}

/// What the running phase of the smoke test measured.
struct Exercised {
    guest: GuestInfo,
    ready_ms: f64,
    pause_resume_ms: f64,
}

/// Runs one sandbox through `create -> start -> pause -> resume -> kill -> wait -> delete`.
pub fn vm_smoke_execute(cmd: VmSmokeCommand) -> Result<ExitCode> {
    let runtime = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
        .context("create Tokio runtime for vm-smoke")?;

    runtime.block_on(run_smoke(cmd))?;
    Ok(ExitCode::SUCCESS)
}

async fn run_smoke(cmd: VmSmokeCommand) -> Result<()> {
    let data_dir = cmd.storage.data_dir;
    let driver = FirecrackerDriver::new(
        cmd.firecracker
            .unwrap_or_else(|| data_dir.join("bin/firecracker")),
    );
    let req = CreateRequest {
        id: generate_sandbox_id()?,
        template: cmd
            .template
            .unwrap_or_else(|| data_dir.join("templates/base-m1/rootfs.ext4")),
        kernel: cmd
            .kernel
            .unwrap_or_else(|| data_dir.join("kernels/vmlinux-arm64")),
        vcpus: cmd.vcpu,
        mem_mib: cmd.mem_mib,
        logs: if cmd.keep_logs {
            Logs::Keep
        } else {
            Logs::Remove
        },
    };
    let layout = DataLayout::new(&data_dir);
    let limit = Duration::from_secs(cmd.timeout_secs.max(1));

    // Created: rootfs cloned, Firecracker spawned and configured, vCPUs not running yet.
    let t_create = Instant::now();
    let sandbox = within(
        limit,
        "create sandbox",
        Sandbox::create(&driver, &layout, req),
    )
    .await?;
    let create_ms = elapsed_ms(t_create);

    // Keep the result instead of returning early so teardown below always runs.
    let exercised = exercise(&sandbox, limit).await;
    if exercised.is_err() {
        dump_diagnostics(sandbox.console_log());
    }

    // Always tear down, exactly as containerd would: Kill -> Wait -> Delete.
    let t_shutdown = Instant::now();
    sandbox.kill();
    let exit = sandbox.wait().await;
    let shutdown_ms = elapsed_ms(t_shutdown);
    let sandbox_id = sandbox.id().to_string();
    sandbox.delete().context("delete sandbox")?;
    let exercised = exercised?;

    let report = SmokeReport {
        sandbox_id,
        yld_version: exercised.guest.version,
        guest_pid: exercised.guest.pid,
        create_ms,
        ready_ms: exercised.ready_ms,
        pause_resume_ms: exercised.pause_resume_ms,
        shutdown_ms,
        exit_signal: exit.signal,
    };

    if cmd.json {
        println!("{}", serde_json::to_string_pretty(&report)?);
    } else {
        println!(
            "PASS: MicroVM lifecycle smoke succeeded (sandbox={}, yld={}, pid={})",
            report.sandbox_id, report.yld_version, report.guest_pid
        );
        println!(
            "  create_ms={:.1}  ready_ms={:.1}  pause_resume_ms={:.1}  shutdown_ms={:.1}  exit={exit}",
            report.create_ms, report.ready_ms, report.pause_resume_ms, report.shutdown_ms
        );
    }
    Ok(())
}

/// Starts the guest, then checks it survives a pause/resume cycle.
async fn exercise(sandbox: &Sandbox<FirecrackerVm>, limit: Duration) -> Result<Exercised> {
    let t_ready = Instant::now();
    let guest = within(limit, "start sandbox", sandbox.start()).await?;
    let ready_ms = elapsed_ms(t_ready);
    if guest.pid != 1 {
        bail!("yld must run as PID 1, got pid {}", guest.pid);
    }

    let t_cycle = Instant::now();
    within(limit, "pause sandbox", sandbox.pause()).await?;
    within(limit, "resume sandbox", sandbox.resume()).await?;
    // A fresh connection after resume proves both the vCPUs and the vsock device came back.
    let again = within(limit, "ping after resume", sandbox.ping()).await?;
    let pause_resume_ms = elapsed_ms(t_cycle);
    if again != guest {
        bail!("guest identity changed across pause/resume: {guest:?} -> {again:?}");
    }

    Ok(Exercised {
        guest,
        ready_ms,
        pause_resume_ms,
    })
}

/// Bounds `fut` by `limit`, labelling both timeouts and failures with `what`.
async fn within<T>(limit: Duration, what: &str, fut: impl Future<Output = Result<T>>) -> Result<T> {
    match timeout(limit, fut).await {
        Ok(res) => res.with_context(|| what.to_owned()),
        Err(_) => Err(anyhow!("{what} timed out after {limit:?}")),
    }
}

fn generate_sandbox_id() -> Result<SandboxId> {
    let mut bytes = [0_u8; 16];
    if let Ok(mut urandom) = File::open("/dev/urandom")
        && urandom.read_exact(&mut bytes).is_ok()
    {
        return encode_hex_id(&bytes);
    }

    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_nanos();
    bytes[..16].copy_from_slice(&nanos.to_be_bytes());
    let pid_bytes = std::process::id().to_be_bytes();
    bytes[..4].copy_from_slice(&pid_bytes);
    encode_hex_id(&bytes)
}

fn encode_hex_id(bytes: &[u8; 16]) -> Result<SandboxId> {
    use std::fmt::Write as _;
    let mut hex = String::with_capacity(32);
    for b in bytes {
        let _ = write!(hex, "{b:02x}");
    }
    SandboxId::try_new(hex).context("encode generated sandbox id")
}

fn elapsed_ms(start: Instant) -> f64 {
    start.elapsed().as_secs_f64() * 1000.0
}

fn dump_diagnostics(console_log: &Path) {
    let Ok(text) = fs::read_to_string(console_log) else {
        return;
    };
    let lines: Vec<&str> = text.lines().collect();
    eprintln!("=== console.log ({}) ===", console_log.display());
    for line in &lines[lines.len().saturating_sub(20)..] {
        eprintln!("  {line}");
    }
}
