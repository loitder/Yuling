//! Integration test verifying `yuling.shim.v1.ShimExtService` over `ttrpc` Unix sockets.

use std::fs;
use std::time::{Duration, SystemTime, UNIX_EPOCH};
use tokio::sync::oneshot;
use ttrpc::r#async::Client;
use ttrpc::context;
use yl_shim::config::{DataLayout, RUNTIME_ID};
use yl_shim::ext_api::serve_unix_with_shutdown;
use yl_shim_api::v1::shim_ext::{GetShimInfoRequest, RunHostProbeRequest};
use yl_shim_api::v1::shim_ext_ttrpc::ShimExtServiceClient;

#[tokio::test]
async fn ttrpc_unix_socket_roundtrip_serves_shim_info_and_host_probe() {
    let nonce = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .expect("system clock")
        .as_nanos();
    let dir = std::env::temp_dir().join(format!("yl-shim-ttrpc-{}-{nonce}", std::process::id()));
    fs::create_dir_all(&dir).expect("create temp test dir");
    let sock_path = dir.join("shim-ext.sock");

    let (shutdown_tx, shutdown_rx) = oneshot::channel::<()>();
    let layout = DataLayout::new(&dir);
    let server_sock = sock_path.clone();
    let server_task = tokio::spawn(async move {
        serve_unix_with_shutdown(&server_sock, &layout, async move {
            let _ = shutdown_rx.await;
        })
        .await
    });

    for _ in 0..100 {
        if sock_path.exists() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert!(sock_path.exists(), "ttrpc Unix socket did not appear");

    let addr = format!("unix://{}", sock_path.display());
    let client = Client::connect(&addr)
        .await
        .expect("connect ttrpc client over Unix socket");
    let rpc = ShimExtServiceClient::new(client);

    let info_resp = rpc
        .get_shim_info(
            context::with_timeout(5_000_000_000),
            &GetShimInfoRequest::new(),
        )
        .await
        .expect("GetShimInfo RPC");
    let info = info_resp.info.into_option().expect("ShimInfo present");
    assert_eq!(info.runtime_id, RUNTIME_ID);
    assert_eq!(info.shim_version, env!("CARGO_PKG_VERSION"));
    assert_eq!(info.data_dir, dir.display().to_string());
    assert_eq!(info.os, std::env::consts::OS);
    assert_eq!(info.arch, std::env::consts::ARCH);

    let probe_resp = rpc
        .run_host_probe(
            context::with_timeout(5_000_000_000),
            &RunHostProbeRequest::new(),
        )
        .await
        .expect("RunHostProbe RPC");
    let report = probe_resp
        .report
        .into_option()
        .expect("HostProbeReport present");
    assert_eq!(report.data_dir, dir.display().to_string());
    assert!(
        !report.checks.is_empty(),
        "HostProbeReport should contain at least one check"
    );

    let _ = shutdown_tx.send(());
    server_task
        .await
        .expect("server join")
        .expect("server clean shutdown");
    assert!(
        !sock_path.exists(),
        "socket cleanup guard should remove Unix socket on exit"
    );
    let _ = fs::remove_dir_all(&dir);
}
