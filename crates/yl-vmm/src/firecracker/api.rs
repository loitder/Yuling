//! Firecracker REST endpoints used by Yuling, grouped by lifecycle phase.

use super::http;
use crate::error::{Error, Result};
use serde_json::{Value, json};
use std::io;
use std::path::{Path, PathBuf};

/// Guest CID; any value `>= 3` works because every VM gets its own `vsock` socket.
const GUEST_CID: u32 = 3;
/// Drive ID of the root block device.
const ROOT_DRIVE: &str = "rootfs";

/// Client for one Firecracker API socket.
///
/// Stateless apart from the socket path: every call opens a fresh connection, so the client is
/// trivially safe to share and a failed request never poisons later ones. Methods are thin
/// mappings onto endpoints; Firecracker itself validates argument ranges and state.
#[derive(Debug)]
pub(super) struct Api {
    sock: PathBuf,
}

impl Api {
    /// Targets the API socket Firecracker was started with (`--api-sock`).
    pub(super) fn new(sock: impl Into<PathBuf>) -> Self {
        Self { sock: sock.into() }
    }

    // ---- Introspection (any state) ----

    /// `GET /`: succeeds once the API server accepts requests.
    pub(super) async fn ping(&self) -> Result<()> {
        self.call("GET", "/", None).await
    }

    // ---- Pre-boot configuration (`Not started` only) ----
    //
    // Firecracker accepts these only before `InstanceStart`; afterwards it answers 400.

    /// `PUT /machine-config`: vCPU count and guest memory size.
    pub(super) async fn put_machine_config(&self, vcpus: u8, mem_mib: u32) -> Result<()> {
        let body = json!({ "vcpu_count": vcpus, "mem_size_mib": mem_mib });
        self.call("PUT", "/machine-config", Some(body)).await
    }

    /// `PUT /boot-source`: uncompressed kernel image and kernel command line.
    pub(super) async fn put_boot_source(&self, kernel: &Path, boot_args: &str) -> Result<()> {
        let body = json!({ "kernel_image_path": utf8(kernel)?, "boot_args": boot_args });
        self.call("PUT", "/boot-source", Some(body)).await
    }

    /// `PUT /drives/rootfs`: the sandbox's CoW clone as the writable root device (`/dev/vda`).
    ///
    /// Read-write is safe because every sandbox owns a private clone of the template.
    pub(super) async fn put_root_drive(&self, rootfs: &Path) -> Result<()> {
        let body = json!({
            "drive_id": ROOT_DRIVE,
            "path_on_host": utf8(rootfs)?,
            "is_root_device": true,
            "is_read_only": false,
        });
        self.call("PUT", &format!("/drives/{ROOT_DRIVE}"), Some(body))
            .await
    }

    /// `PUT /vsock`: hybrid `vsock` device. Firecracker listens on `uds` on the host side, and
    /// guest-port connections are made there with the `CONNECT` handshake (see `vsock.rs`).
    pub(super) async fn put_vsock(&self, uds: &Path) -> Result<()> {
        let body = json!({ "guest_cid": GUEST_CID, "uds_path": utf8(uds)? });
        self.call("PUT", "/vsock", Some(body)).await
    }

    // ---- Runtime control ----

    /// `PUT /actions InstanceStart`: runs guest vCPUs for the first time.
    pub(super) async fn start(&self) -> Result<()> {
        let body = json!({ "action_type": "InstanceStart" });
        self.call("PUT", "/actions", Some(body)).await
    }

    /// `PATCH /vm Paused`: freezes guest vCPUs; memory and devices stay as they are.
    pub(super) async fn pause(&self) -> Result<()> {
        self.call("PATCH", "/vm", Some(json!({ "state": "Paused" })))
            .await
    }

    /// `PATCH /vm Resumed`: lets paused vCPUs run again.
    pub(super) async fn resume(&self) -> Result<()> {
        self.call("PATCH", "/vm", Some(json!({ "state": "Resumed" })))
            .await
    }

    /// Sends one request; maps non-2xx statuses to [`Error::Api`] with the `fault_message`.
    async fn call(&self, method: &'static str, path: &str, body: Option<Value>) -> Result<()> {
        // Serialize up front so the wire layer only ever sees bytes.
        let body = body.map(|value| value.to_string());
        let resp = http::send(&self.sock, method, path, body.as_deref().map(str::as_bytes))
            .await
            .map_err(Error::io(format!("vmm api {method} {path}")))?;
        if (200..300).contains(&resp.status) {
            return Ok(());
        }
        Err(Error::Api {
            method,
            path: path.to_owned(),
            status: resp.status,
            fault: fault_message(&resp.body),
        })
    }
}

/// Paths travel as JSON strings, so a non-UTF-8 path is rejected here instead of being mangled.
fn utf8(path: &Path) -> Result<&str> {
    path.to_str().ok_or_else(|| Error::Io {
        context: format!("path {}", path.display()),
        source: io::Error::new(io::ErrorKind::InvalidInput, "not valid UTF-8"),
    })
}

/// Extracts Firecracker's `{"fault_message": "..."}` error body, falling back to the raw text.
fn fault_message(body: &[u8]) -> String {
    serde_json::from_slice::<Value>(body)
        .ok()
        .and_then(|v| v.get("fault_message")?.as_str().map(str::to_owned))
        .unwrap_or_else(|| String::from_utf8_lossy(body).trim().to_owned())
}
