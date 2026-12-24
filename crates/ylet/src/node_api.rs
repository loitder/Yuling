//! Southbound `Node API v1` gRPC server (`yuling.node.v1.NodeService`) consumed by the Go control plane.

use crate::config::DataLayout;
use crate::probe::{self, run_host_checks};
use anyhow::{Context, Result, bail};
use std::fs;
use std::future::Future;
use std::os::unix::fs::{FileTypeExt, PermissionsExt};
use std::path::{Path, PathBuf};
use tokio::net::UnixListener;
use tokio_stream::wrappers::UnixListenerStream;
use tonic::transport::Server;
use tonic::{Request, Response, Status};
use tracing::info;
use yl_node_api::v1::node_service_server::{NodeService, NodeServiceServer};
use yl_node_api::v1::{
    self as nodev1, GetNodeInfoRequest, GetNodeInfoResponse, RunDoctorRequest, RunDoctorResponse,
};

/// `tonic` implementation of `yuling.node.v1.NodeService`.
#[derive(Clone, Debug)]
pub struct NodeServiceHandler {
    layout: DataLayout,
}

impl NodeServiceHandler {
    /// Creates a new handler bound to the node's storage layout.
    #[must_use]
    pub const fn new(layout: DataLayout) -> Self {
        Self { layout }
    }

    /// Wraps this handler into a `tonic` gRPC service ready for registration.
    #[must_use]
    pub fn into_server(self) -> NodeServiceServer<Self> {
        NodeServiceServer::new(self)
    }
}

#[tonic::async_trait]
impl NodeService for NodeServiceHandler {
    async fn get_node_info(
        &self,
        _request: Request<GetNodeInfoRequest>,
    ) -> std::result::Result<Response<GetNodeInfoResponse>, Status> {
        let root = self.layout.root().to_path_buf();
        let report = tokio::task::spawn_blocking(move || run_host_checks(&root))
            .await
            .map_err(|err| Status::internal(format!("host probe task failed: {err}")))?;

        let info = nodev1::NodeInfo {
            node_version: env!("CARGO_PKG_VERSION").to_owned(),
            os: report.os.clone(),
            arch: report.arch.clone(),
            data_dir: self.layout.root().display().to_string(),
            healthy: report.is_healthy(),
            active_sandboxes: 0,
        };

        Ok(Response::new(GetNodeInfoResponse { info: Some(info) }))
    }

    async fn run_doctor(
        &self,
        _request: Request<RunDoctorRequest>,
    ) -> std::result::Result<Response<RunDoctorResponse>, Status> {
        let root = self.layout.root().to_path_buf();
        let report = tokio::task::spawn_blocking(move || run_host_checks(&root))
            .await
            .map_err(|err| Status::internal(format!("host probe task failed: {err}")))?;

        Ok(Response::new(RunDoctorResponse {
            report: Some(report.into()),
        }))
    }
}

impl From<probe::CheckStatus> for nodev1::CheckStatus {
    fn from(status: probe::CheckStatus) -> Self {
        match status {
            probe::CheckStatus::Pass => Self::Pass,
            probe::CheckStatus::Warn => Self::Warn,
            probe::CheckStatus::Fail => Self::Fail,
        }
    }
}

impl From<probe::CheckItem> for nodev1::CheckItem {
    fn from(item: probe::CheckItem) -> Self {
        Self {
            name: item.name,
            status: nodev1::CheckStatus::from(item.status) as i32,
            detail: item.detail,
        }
    }
}

impl From<probe::DoctorReport> for nodev1::DoctorReport {
    fn from(report: probe::DoctorReport) -> Self {
        Self {
            os: report.os,
            arch: report.arch,
            data_dir: report.data_dir.display().to_string(),
            checks: report.checks.into_iter().map(Into::into).collect(),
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

/// Prepares the parent directory, removes any stale socket, and binds a Unix listener.
///
/// # Errors
///
/// Returns an error if `socket_path` has no parent, points to a non-socket file,
/// cannot be bound, or fails permission updates.
pub fn bind_unix_listener(socket_path: &Path) -> Result<UnixListener> {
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

    let listener = UnixListener::bind(socket_path)
        .with_context(|| format!("bind Unix socket {}", socket_path.display()))?;
    fs::set_permissions(socket_path, fs::Permissions::from_mode(0o660))
        .with_context(|| format!("set permissions on {}", socket_path.display()))?;

    Ok(listener)
}

/// Runs the `Node API v1` gRPC server over a Unix domain socket until `shutdown` resolves.
///
/// # Errors
///
/// Returns an error if binding the Unix socket or serving gRPC fails.
pub async fn serve_unix_with_shutdown<F>(
    socket_path: &Path,
    layout: &DataLayout,
    shutdown: F,
) -> Result<()>
where
    F: Future<Output = ()> + Send + 'static,
{
    let listener = bind_unix_listener(socket_path)?;
    let _socket_guard = SocketCleanupGuard(socket_path.to_path_buf());
    let incoming = UnixListenerStream::new(listener);

    info!(
        version = env!("CARGO_PKG_VERSION"),
        socket = %socket_path.display(),
        data_dir = %layout.root().display(),
        protocol = "grpc/yuling.node.v1.NodeService",
        "ylet Node API v1 listening"
    );

    Server::builder()
        .add_service(NodeServiceHandler::new(layout.clone()).into_server())
        .serve_with_incoming_shutdown(incoming, shutdown)
        .await
        .context("serve Node API v1 gRPC over Unix socket")?;

    Ok(())
}

/// Starts a multi-threaded Tokio runtime and serves `Node API v1` gRPC on `socket_path`
/// until `SIGINT` or `SIGTERM` is received.
///
/// # Errors
///
/// Returns an error if creating the async runtime, binding the Unix socket,
/// or serving gRPC fails.
pub fn serve_unix(socket_path: &Path, layout: &DataLayout) -> Result<()> {
    let runtime = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
        .context("create Tokio runtime for ylet gRPC server")?;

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
    info!("received shutdown signal, draining ylet Node API v1 gRPC server");
}
