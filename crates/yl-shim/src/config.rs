//! Runtime configuration defaults, data layout, and compile-time capability manifest for `yl-shim`.

use serde::Serialize;
use std::path::{Path, PathBuf};

/// Containerd shim-v2 runtime identifier (`io.containerd.yuling.v2`).
pub const RUNTIME_ID: &str = "io.containerd.yuling.v2";

/// Extension `ttrpc` protocol identifier exposed by `yl-shim`.
pub const EXT_PROTOCOL: &str = "ttrpc/yuling.shim.v1.ShimExtService";

/// Default root directory on an XFS (`reflink=1`) volume holding templates and sandboxes.
pub const DEFAULT_DATA_DIR: &str = "/var/lib/yuling";

/// Default Unix domain socket path for standalone `ShimExtService` (`ttrpc`) diagnostics.
pub const DEFAULT_SHIM_EXT_SOCKET: &str = "/var/lib/yuling/run/yl-shim.sock";

/// Compile-time capability declaration emitted by `--print-capabilities` so
/// `ylet` can check runtime features without probing on the sandbox create hot path.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct Capabilities {
    /// Standard `containerd-shim-v2` runtime identifier.
    pub runtime_id: &'static str,
    /// Semantic version compiled into this shim binary.
    pub shim_version: &'static str,
    /// Target operating system (`std::env::consts::OS`).
    pub os: &'static str,
    /// Target CPU architecture (`std::env::consts::ARCH`).
    pub arch: &'static str,
    /// Intra-node extension RPC protocol identifier.
    pub ext_protocol: &'static str,
    /// Static capability flags supported by this build.
    pub features: &'static [&'static str],
}

/// Returns the static compile-time capability manifest for this `yl-shim` build.
#[must_use]
pub const fn compile_time_capabilities() -> Capabilities {
    Capabilities {
        runtime_id: RUNTIME_ID,
        shim_version: env!("CARGO_PKG_VERSION"),
        os: std::env::consts::OS,
        arch: std::env::consts::ARCH,
        ext_protocol: EXT_PROTOCOL,
        features: &["host_probe", "shim_v2_skeleton", "ttrpc_ext"],
    }
}

/// Runtime paths derived from a node's root data directory.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct DataLayout {
    root: PathBuf,
}

impl DataLayout {
    /// Creates a [`DataLayout`] anchored at `root`.
    #[must_use]
    pub fn new(root: impl Into<PathBuf>) -> Self {
        Self { root: root.into() }
    }

    /// Root data directory (expected to reside on XFS with `reflink=1`).
    #[must_use]
    pub fn root(&self) -> &Path {
        &self.root
    }
}

impl Default for DataLayout {
    fn default() -> Self {
        Self::new(DEFAULT_DATA_DIR)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn compile_time_capabilities_serializes_expected_contract() {
        let caps = compile_time_capabilities();
        let value = serde_json::to_value(&caps).expect("serialize capabilities");
        assert_eq!(value["runtime_id"], RUNTIME_ID);
        assert_eq!(value["ext_protocol"], EXT_PROTOCOL);
        assert_eq!(value["os"], std::env::consts::OS);
        assert_eq!(value["arch"], std::env::consts::ARCH);
        assert!(
            value["features"]
                .as_array()
                .is_some_and(|items| !items.is_empty()),
            "capabilities features must not be empty"
        );
    }
}
