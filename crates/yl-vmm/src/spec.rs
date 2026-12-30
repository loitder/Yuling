//! Hypervisor-neutral description of one MicroVM.

use std::path::PathBuf;

/// Default guest kernel command line (both `aarch64` and `x86_64` Firecracker emulate `ttyS0`).
pub const DEFAULT_BOOT_ARGS: &str =
    "console=ttyS0 quiet loglevel=4 reboot=k panic=1 pci=off init=/sbin/init";

/// What MicroVM to create; carries no VMM-specific field names.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct VmSpec {
    /// Sandbox identifier, also used as the VMM instance ID (alphanumeric and `-`, 1–64 chars).
    pub id: String,
    /// Number of guest vCPUs.
    pub vcpus: u8,
    /// Guest memory in MiB.
    pub mem_mib: u32,
    /// Uncompressed guest kernel image.
    pub kernel: PathBuf,
    /// Guest kernel command line, usually [`DEFAULT_BOOT_ARGS`].
    pub boot_args: String,
    /// Writable root block device (a per-sandbox CoW clone).
    pub rootfs: PathBuf,
    /// Directory owned by this VM for its runtime sockets and `console.log`.
    pub run_dir: PathBuf,
}
