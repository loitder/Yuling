use hyper_util::rt::TokioIo;
use std::path::PathBuf;
use std::time::{Duration, SystemTime, UNIX_EPOCH};
use tokio::net::UnixStream;
use tokio::sync::oneshot;
use tonic::transport::{Endpoint, Uri};
use tower::service_fn;
use yl_node_api::v1::node_service_client::NodeServiceClient;
use yl_node_api::v1::{GetNodeInfoRequest, RunDoctorRequest};
use ylet::config::DataLayout;
use ylet::node_api::serve_unix_with_shutdown;

fn temp_socket_path(tag: &str) -> PathBuf {
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .expect("system clock after UNIX_EPOCH")
        .as_nanos();
    // Keep socket path well under the 104-byte macOS sun_path limit.
    std::env::temp_dir().join(format!("yl-{tag}-{}-{nanos}.sock", std::process::id()))
}

#[tokio::test]
async fn grpc_unix_socket_roundtrip_serves_node_info_and_doctor() {
    let sock_path = temp_socket_path("grpc");
    let layout = DataLayout::new("/var/lib/yuling-test");
    let (shutdown_tx, shutdown_rx) = oneshot::channel::<()>();

    let server_sock = sock_path.clone();
    let server_layout = layout.clone();
    let server_task = tokio::spawn(async move {
        serve_unix_with_shutdown(&server_sock, &server_layout, async move {
            let _ = shutdown_rx.await;
        })
        .await
    });

    for _ in 0..50 {
        if sock_path.exists() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert!(
        sock_path.exists(),
        "expected Unix socket {} to be bound",
        sock_path.display()
    );

    let connect_path = sock_path.clone();
    let channel = Endpoint::try_from("http://[::]:50051")
        .expect("valid placeholder endpoint URI")
        .connect_with_connector(service_fn(move |_: Uri| {
            let path = connect_path.clone();
            async move {
                let stream = UnixStream::connect(path).await?;
                Ok::<_, std::io::Error>(TokioIo::new(stream))
            }
        }))
        .await
        .expect("connect tonic gRPC client over Unix socket");

    let mut client = NodeServiceClient::new(channel);

    let info_resp = client
        .get_node_info(GetNodeInfoRequest {})
        .await
        .expect("GetNodeInfo RPC")
        .into_inner();
    let info = info_resp.info.expect("NodeInfo payload present");
    assert_eq!(info.data_dir, "/var/lib/yuling-test");
    assert_eq!(info.active_sandboxes, 0);
    assert!(!info.node_version.is_empty());

    let doctor_resp = client
        .run_doctor(RunDoctorRequest {})
        .await
        .expect("RunDoctor RPC")
        .into_inner();
    let report = doctor_resp.report.expect("DoctorReport payload present");
    assert_eq!(report.data_dir, "/var/lib/yuling-test");
    assert!(!report.checks.is_empty());

    let _ = shutdown_tx.send(());
    server_task
        .await
        .expect("server task join")
        .expect("clean gRPC server shutdown");
}
