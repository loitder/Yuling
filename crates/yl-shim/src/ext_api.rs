//! Intra-node `ttrpc` extension server (`yuling.shim.v1.ShimExtService`) over Unix domain sockets.

use crate::config::{DataLayout, RUNTIME_ID};
use crate::probe::{self, run_host_checks};
use anyhow::{Context, Result, bail};
use async_trait::async_trait;
use protobuf::{EnumOrUnknown, MessageField};
use std::fs;
use std::future::Future;
use std::os::unix::fs::{FileTypeExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::sync::Arc;
use tracing::info;
use ttrpc::r#async::{Server, TtrpcContext};
use ttrpc::{Code, Error as TtrpcError, Result as TtrpcResult};
use yl_shim_api::v1::shim_ext::{
    GetShimInfoRequest, GetShimInfoResponse, HostProbeReport, ProbeCheck, ProbeStatus,
    RunHostProbeRequest, RunHostProbeResponse, ShimInfo,
};
use yl_shim_api::v1::shim_ext_ttrpc::{ShimExtService, create_shim_ext_service};

/// Async `ttrpc` handler implementing `yuling.shim.v1.ShimExtService`.
#[derive(Clone, Debug)]
pub struct ShimExtHandler {
    layout: DataLayout,
}

impl ShimExtHandler {
    /// Creates a new `ShimExtService` handler anchored at `layout`.
    #[must_use]
    pub const fn new(layout: DataLayout) -> Self {
        Self { layout }
    }
}

#[async_trait]
impl ShimExtService for ShimExtHandler {
    async fn get_shim_info(
        &self,
        _ctx: &TtrpcContext,
        _req: GetShimInfoRequest,
    ) -> TtrpcResult<GetShimInfoResponse> {
        let root = self.layout.root().to_path_buf();
        let report = tokio::task::spawn_blocking(move || run_host_checks(&root))
            .await
            .map_err(|err| {
                TtrpcError::RpcStatus(ttrpc::get_status(
                    Code::INTERNAL,
                    format!("host probe task failed: {err}"),
                ))
            })?;

        let info = ShimInfo {
            shim_version: env!("CARGO_PKG_VERSION").to_owned(),
            runtime_id: RUNTIME_ID.to_owned(),
            os: report.os.clone(),
            arch: report.arch.clone(),
            data_dir: self.layout.root().display().to_string(),
            healthy: report.is_healthy(),
            active_sandboxes: 0,
            ..Default::default()
        };

        Ok(GetShimInfoResponse {
            info: MessageField::some(info),
            ..Default::default()
        })
    }

    async fn run_host_probe(
        &self,
        _ctx: &TtrpcContext,
        req: RunHostProbeRequest,
    ) -> TtrpcResult<RunHostProbeResponse> {
        let target_dir = if req.data_dir.trim().is_empty() {
            self.layout.root().to_path_buf()
        } else {
            PathBuf::from(req.data_dir.trim())
        };

        let report = tokio::task::spawn_blocking(move || run_host_checks(&target_dir))
            .await
            .map_err(|err| {
                TtrpcError::RpcStatus(ttrpc::get_status(
                    Code::INTERNAL,
                    format!("host probe task failed: {err}"),
                ))
            })?;

        Ok(RunHostProbeResponse {
            report: MessageField::some(report.into()),
            ..Default::default()
        })
    }
}

impl From<probe::CheckStatus> for ProbeStatus {
    fn from(status: probe::CheckStatus) -> Self {
        match status {
            probe::CheckStatus::Pass => Self::PROBE_STATUS_PASS,
            probe::CheckStatus::Warn => Self::PROBE_STATUS_WARN,
            probe::CheckStatus::Fail => Self::PROBE_STATUS_FAIL,
        }
    }
}

impl From<probe::CheckItem> for ProbeCheck {
    fn from(item: probe::CheckItem) -> Self {
        Self {
            name: item.name,
            status: EnumOrUnknown::new(ProbeStatus::from(item.status)),
            detail: item.detail,
            ..Default::default()
        }
    }
}

impl From<probe::DoctorReport> for HostProbeReport {
    fn from(report: probe::DoctorReport) -> Self {
        Self {
            os: report.os,
            arch: report.arch,
            data_dir: report.data_dir.display().to_string(),
            checks: report.checks.into_iter().map(Into::into).collect(),
            ..Default::default()
        }
    }
}

/// Removes the bound Unix socket file on server exit.
struct SocketCleanupGuard(PathBuf);

impl Drop for SocketCleanupGuard {
    fn drop(&mut self) {
        let _ = fs::remove_file(&self.0);
    }
}

/// Prepares the parent directory and removes any stale Unix socket file safely.
///
/// # Errors
///
/// Returns an error if `socket_path` has no parent, points to a non-socket file,
/// or cannot be prepared.
pub fn prepare_unix_socket_path(socket_path: &Path) -> Result<()> {
    let parent = socket_path
        .parent()
        .context("Unix socket path must have a parent directory")?;
    fs::create_dir_all(parent)
        .with_context(|| format!("create socket parent directory {}", parent.display()))?;

    if let Ok(meta) = fs::symlink_metadata(socket_path) {
        if !meta.file_type().is_socket() {
            bail!(
                "refusing to remove non-socket file at {}",
                socket_path.display()
            );
        }
        fs::remove_file(socket_path)
            .with_context(|| format!("remove stale socket {}", socket_path.display()))?;
    }
    Ok(())
}

/// Runs the `ShimExtService` `ttrpc` server over a Unix domain socket until `shutdown` resolves.
///
/// # Errors
///
/// Returns an error if preparing or binding the Unix socket, starting, or shutting down `ttrpc` fails.
pub async fn serve_unix_with_shutdown<F>(
    socket_path: &Path,
    layout: &DataLayout,
    shutdown: F,
) -> Result<()>
where
    F: Future<Output = ()> + Send + 'static,
{
    prepare_unix_socket_path(socket_path)?;

    let addr = format!("unix://{}", socket_path.display());
    let service = create_shim_ext_service(Arc::new(ShimExtHandler::new(layout.clone())));
    let mut server = Server::new()
        .bind(&addr)
        .with_context(|| format!("bind ttrpc Unix socket {addr}"))?
        .register_service(service);

    let _socket_guard = SocketCleanupGuard(socket_path.to_path_buf());
    if socket_path.exists() {
        fs::set_permissions(socket_path, fs::Permissions::from_mode(0o660))
            .with_context(|| format!("set permissions on {}", socket_path.display()))?;
    }

    server
        .start()
        .await
        .with_context(|| format!("start ttrpc ShimExtService on {addr}"))?;

    info!(
        version = env!("CARGO_PKG_VERSION"),
        runtime_id = RUNTIME_ID,
        socket = %socket_path.display(),
        data_dir = %layout.root().display(),
        protocol = "ttrpc/yuling.shim.v1.ShimExtService",
        "yl-shim extension ttrpc server listening"
    );

    shutdown.await;

    server
        .shutdown()
        .await
        .context("shutdown ttrpc ShimExtService server")?;

    Ok(())
}

/// Starts a multi-threaded Tokio runtime and serves `ShimExtService` over `ttrpc` UDS
/// until `SIGINT` or `SIGTERM` is received.
///
/// # Errors
///
/// Returns an error if creating the async runtime or serving `ttrpc` fails.
pub fn serve_unix(socket_path: &Path, layout: &DataLayout) -> Result<()> {
    let runtime = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
        .context("create Tokio runtime for yl-shim ttrpc server")?;

    runtime.block_on(serve_unix_with_shutdown(
        socket_path,
        layout,
        shutdown_signal(),
    ))
}

async fn shutdown_signal() {
    let ctrl_c = async {
        let _ = tokio::signal::ctrl_c().await;
    };

    #[cfg(unix)]
    let terminate = async {
        if let Ok(mut sigterm) =
            tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())
        {
            sigterm.recv().await;
        } else {
            std::future::pending::<()>().await;
        }
    };

    #[cfg(not(unix))]
    let terminate = std::future::pending::<()>();

    tokio::select! {
        () = ctrl_c => {}
        () = terminate => {}
    }
    info!("received shutdown signal, draining yl-shim ttrpc server");
}
