//! Runtime configuration defaults and filesystem layout conventions for `yl-shim`.

use std::path::{Path, PathBuf};

/// Containerd shim-v2 runtime identifier (`io.containerd.yuling.v2`).
pub const RUNTIME_ID: &str = "io.containerd.yuling.v2";

/// Default root directory on an XFS (`reflink=1`) volume holding templates and sandboxes.
pub const DEFAULT_DATA_DIR: &str = "/var/lib/yuling";

/// Default Unix domain socket path for standalone `ShimExtService` (`ttrpc`) diagnostics.
pub const DEFAULT_SHIM_EXT_SOCKET: &str = "/var/lib/yuling/run/yl-shim.sock";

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

    /// Directory storing read-only base templates (`rootfs.ext4` + `manifest.json`).
    #[must_use]
    pub fn templates_dir(&self) -> PathBuf {
        self.root.join("templates")
    }

    /// Directory storing active and paused per-sandbox CoW working directories.
    #[must_use]
    pub fn sandboxes_dir(&self) -> PathBuf {
        self.root.join("sandboxes")
    }

    /// Directory storing pinned guest Linux `vmlinux` images.
    #[must_use]
    pub fn kernels_dir(&self) -> PathBuf {
        self.root.join("kernels")
    }

    /// Runtime directory holding sockets and lock files.
    #[must_use]
    pub fn run_dir(&self) -> PathBuf {
        self.root.join("run")
    }
}

impl Default for DataLayout {
    fn default() -> Self {
        Self::new(DEFAULT_DATA_DIR)
    }
}
