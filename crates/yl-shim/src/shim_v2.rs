//! Standard `containerd-shim-v2` (`io.containerd.yuling.v2`) async runtime skeleton.
//!
//! M0.5 establishes the `containerd -> containerd-shim-yuling-v2` binary and `ttrpc`
//! lifecycle boundary. M1 wires `crates/yl-vmm`, `crates/yl-cow`, and `crates/yl-net`
//! into the `Task` RPC handlers below.

use crate::config::RUNTIME_ID;
use async_trait::async_trait;
use containerd_shim::asynchronous::{ExitSignal, Shim, run, spawn};
use containerd_shim::publisher::RemotePublisher;
use containerd_shim::{Config, Error, Flags, StartOpts, TtrpcResult};
use containerd_shim_protos::api::{self, DeleteResponse};
use containerd_shim_protos::shim_async::Task;
use containerd_shim_protos::ttrpc::r#async::TtrpcContext;
use std::fmt;
use std::sync::Arc;
use tracing::info;

/// `containerd-shim-v2` service skeleton for the `io.containerd.yuling.v2` runtime.
#[derive(Clone)]
pub struct YulingShim {
    id: String,
    exit: Arc<ExitSignal>,
}

impl fmt::Debug for YulingShim {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("YulingShim")
            .field("id", &self.id)
            .finish_non_exhaustive()
    }
}

#[async_trait]
impl Shim for YulingShim {
    type T = Self;

    async fn new(_runtime_id: &str, args: &Flags, _config: &mut Config) -> Self {
        Self {
            id: args.id.clone(),
            exit: Arc::new(ExitSignal::default()),
        }
    }

    async fn start_shim(&mut self, opts: StartOpts) -> Result<String, Error> {
        let grouping = opts.id.clone();
        spawn(opts, &grouping, Vec::new()).await
    }

    async fn delete_shim(&mut self) -> Result<DeleteResponse, Error> {
        Ok(DeleteResponse::new())
    }

    async fn wait(&mut self) {
        self.exit.wait().await;
    }

    async fn create_task_service(&self, _publisher: RemotePublisher) -> Self::T {
        self.clone()
    }
}

#[async_trait]
impl Task for YulingShim {
    async fn connect(
        &self,
        _ctx: &TtrpcContext,
        _req: api::ConnectRequest,
    ) -> TtrpcResult<api::ConnectResponse> {
        info!(id = %self.id, runtime_id = RUNTIME_ID, "containerd shim connect");
        Ok(api::ConnectResponse {
            shim_pid: std::process::id(),
            version: env!("CARGO_PKG_VERSION").to_owned(),
            ..Default::default()
        })
    }

    async fn shutdown(
        &self,
        _ctx: &TtrpcContext,
        _req: api::ShutdownRequest,
    ) -> TtrpcResult<api::Empty> {
        info!(id = %self.id, runtime_id = RUNTIME_ID, "containerd shim shutdown");
        self.exit.signal();
        Ok(api::Empty::default())
    }
}

/// Runs the standard `containerd-shim-v2` entrypoint for `io.containerd.yuling.v2`.
pub fn run_shim_v2() {
    let runtime = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
        .expect("create Tokio runtime for containerd-shim-yuling-v2");
    runtime.block_on(run::<YulingShim>(RUNTIME_ID, None));
}
