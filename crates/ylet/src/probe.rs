//! Deep host capability probes verifying KVM, XFS `FICLONE`, `userfaultfd`, and TUN readiness.

use serde::{Deserialize, Serialize};
use std::path::{Path, PathBuf};

/// Status of an individual host capability check.
#[derive(Copy, Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CheckStatus {
    /// Capability is verified and ready for production use.
    Pass,
    /// Capability is functional with caveats (for example IP forwarding not yet enabled).
    Warn,
    /// Required capability is missing or inaccessible.
    Fail,
}

impl CheckStatus {
    /// Short uppercase badge for terminal output.
    #[must_use]
    pub const fn badge(self) -> &'static str {
        match self {
            Self::Pass => "PASS",
            Self::Warn => "WARN",
            Self::Fail => "FAIL",
        }
    }
}

/// Single named probe result within a [`DoctorReport`].
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CheckItem {
    /// Stable machine identifier (such as `"kvm"`, `"storage_reflink"`, `"userfaultfd"`).
    pub name: String,
    /// Outcome of the check.
    pub status: CheckStatus,
    /// Concise human-readable explanation or remediation hint.
    pub detail: String,
}

/// Aggregated host readiness report produced by [`run_host_checks`].
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct DoctorReport {
    /// Operating system name.
    pub os: String,
    /// CPU architecture name.
    pub arch: String,
    /// Evaluated Yuling data directory.
    pub data_dir: PathBuf,
    /// Individual subsystem probe results in execution order.
    pub checks: Vec<CheckItem>,
}

impl DoctorReport {
    /// Returns `true` when no check reported [`CheckStatus::Fail`].
    #[must_use]
    pub fn is_healthy(&self) -> bool {
        self.checks.iter().all(|c| c.status != CheckStatus::Fail)
    }
}

/// Executes all host kernel and storage readiness probes against `data_dir`.
#[must_use]
pub fn run_host_checks(data_dir: &Path) -> DoctorReport {
    #[cfg(target_os = "linux")]
    {
        linux::run_all(data_dir)
    }

    #[cfg(not(target_os = "linux"))]
    {
        DoctorReport {
            os: std::env::consts::OS.to_owned(),
            arch: std::env::consts::ARCH.to_owned(),
            data_dir: data_dir.to_path_buf(),
            checks: vec![CheckItem {
                name: "linux_host".to_owned(),
                status: CheckStatus::Fail,
                detail: format!(
                    "Yuling node runtime requires Linux/KVM (current OS: {}); run inside Lima or bare-metal Linux",
                    std::env::consts::OS
                ),
            }],
        }
    }
}

#[cfg(target_os = "linux")]
mod linux {
    use super::{CheckItem, CheckStatus, DoctorReport};
    use std::ffi::CStr;
    use std::fs::{self, File, OpenOptions};
    use std::io::{Read, Write};
    use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
    use std::os::unix::ffi::OsStrExt;
    use std::os::unix::fs::{FileTypeExt, OpenOptionsExt};
    use std::path::Path;

    #[cfg(target_env = "musl")]
    type IoctlCmd = libc::c_int;
    #[cfg(not(target_env = "musl"))]
    type IoctlCmd = libc::c_ulong;

    const fn ioctl_cmd(code: u32) -> IoctlCmd {
        code as IoctlCmd
    }

    // Linux KVM ioctl numbers (<linux/kvm.h>).
    const KVM_GET_API_VERSION: u32 = 0x0000_AE00;
    const KVM_CREATE_VM: u32 = 0x0000_AE01;
    const KVM_CREATE_VCPU: u32 = 0x0000_AE41;
    #[cfg(target_arch = "aarch64")]
    const KVM_ARM_PREFERRED_TARGET: u32 = 0x8020_AEAF;
    #[cfg(target_arch = "aarch64")]
    const KVM_ARM_VCPU_INIT: u32 = 0x4020_AEAE;
    #[cfg(target_arch = "x86_64")]
    const KVM_GET_VCPU_MMAP_SIZE: u32 = 0x0000_AE04;

    // Linux VFS extent clone ioctl (<linux/fs.h>: _IOW(0x94, 9, int)).
    const FICLONE_IOCTL: u32 = 0x4004_9409;

    // Linux userfaultfd device & API ioctls (<linux/userfaultfd.h>).
    const USERFAULTFD_IOC_NEW: u32 = 0x0000_AA00;
    const UFFDIO_API_IOCTL: u32 = 0xC018_AA3F;
    const UFFD_API_VERSION: u64 = 0xAA;

    #[repr(C)]
    struct UffdioApi {
        api: u64,
        features: u64,
        ioctls: u64,
    }

    pub fn run_all(data_dir: &Path) -> DoctorReport {
        let checks = vec![
            probe_kernel(),
            probe_kvm(),
            probe_storage_reflink(data_dir),
            probe_userfaultfd(),
            probe_network_tun(),
        ];

        DoctorReport {
            os: std::env::consts::OS.to_owned(),
            arch: std::env::consts::ARCH.to_owned(),
            data_dir: data_dir.to_path_buf(),
            checks,
        }
    }

    fn probe_kernel() -> CheckItem {
        // SAFETY: `utsname` is a plain C byte-array struct; `uname` initializes all fields on 0 return.
        let mut uts: libc::utsname = unsafe { std::mem::zeroed() };
        // SAFETY: Passing valid mutable pointer to `uts`.
        let rc = unsafe { libc::uname(&raw mut uts) };
        if rc != 0 {
            return CheckItem {
                name: "kernel".to_owned(),
                status: CheckStatus::Fail,
                detail: format!("uname syscall failed: {}", std::io::Error::last_os_error()),
            };
        }
        // SAFETY: `uts.release` and `uts.machine` are NUL-terminated strings filled by the kernel.
        let release = unsafe { CStr::from_ptr(uts.release.as_ptr()) }.to_string_lossy();
        // SAFETY: Same guarantee from successful `uname`.
        let machine = unsafe { CStr::from_ptr(uts.machine.as_ptr()) }.to_string_lossy();

        let supported = matches!(machine.as_ref(), "aarch64" | "x86_64");
        CheckItem {
            name: "kernel".to_owned(),
            status: if supported {
                CheckStatus::Pass
            } else {
                CheckStatus::Fail
            },
            detail: format!("Linux {release} ({machine})"),
        }
    }

    fn probe_kvm() -> CheckItem {
        let kvm_file = match OpenOptions::new().read(true).write(true).open("/dev/kvm") {
            Ok(file) => file,
            Err(err) => {
                return CheckItem {
                    name: "kvm".to_owned(),
                    status: CheckStatus::Fail,
                    detail: format!(
                        "cannot open /dev/kvm read-write ({err}); ensure hardware/nested KVM is enabled and user is in 'kvm' group"
                    ),
                };
            }
        };

        // SAFETY: `KVM_GET_API_VERSION` takes arg 0 and returns an integer version code.
        let api = unsafe { libc::ioctl(kvm_file.as_raw_fd(), ioctl_cmd(KVM_GET_API_VERSION), 0) };
        if api != 12 {
            return CheckItem {
                name: "kvm".to_owned(),
                status: CheckStatus::Fail,
                detail: format!("unexpected KVM API version {api} (expected 12)"),
            };
        }

        // SAFETY: `KVM_CREATE_VM` creates an ephemeral empty VM and returns a new file descriptor.
        let raw_vm = unsafe { libc::ioctl(kvm_file.as_raw_fd(), ioctl_cmd(KVM_CREATE_VM), 0) };
        if raw_vm < 0 {
            return CheckItem {
                name: "kvm".to_owned(),
                status: CheckStatus::Fail,
                detail: format!("KVM_CREATE_VM failed: {}", std::io::Error::last_os_error()),
            };
        }
        // SAFETY: `raw_vm` is a valid owned file descriptor returned by `KVM_CREATE_VM`.
        let vm_fd = unsafe { OwnedFd::from_raw_fd(raw_vm) };

        match init_ephemeral_vcpu(&kvm_file, &vm_fd) {
            Ok(arch_note) => CheckItem {
                name: "kvm".to_owned(),
                status: CheckStatus::Pass,
                detail: format!("KVM API v12 VM + vCPU hardware creation succeeded ({arch_note})"),
            },
            Err(reason) => CheckItem {
                name: "kvm".to_owned(),
                status: CheckStatus::Fail,
                detail: reason,
            },
        }
    }

    #[cfg(target_arch = "aarch64")]
    fn init_ephemeral_vcpu(_kvm_file: &File, vm_fd: &OwnedFd) -> Result<String, String> {
        let mut target = [0_u8; 32];
        // SAFETY: `target` is a 32-byte buffer matching `struct kvm_vcpu_init` on ARM64.
        if unsafe {
            libc::ioctl(
                vm_fd.as_raw_fd(),
                ioctl_cmd(KVM_ARM_PREFERRED_TARGET),
                target.as_mut_ptr(),
            )
        } < 0
        {
            return Err(format!(
                "KVM_ARM_PREFERRED_TARGET failed: {}",
                std::io::Error::last_os_error()
            ));
        }

        // SAFETY: `KVM_CREATE_VCPU` with index 0 returns a new vCPU descriptor.
        let raw_vcpu = unsafe { libc::ioctl(vm_fd.as_raw_fd(), ioctl_cmd(KVM_CREATE_VCPU), 0) };
        if raw_vcpu < 0 {
            return Err(format!(
                "KVM_CREATE_VCPU failed: {}",
                std::io::Error::last_os_error()
            ));
        }
        // SAFETY: `raw_vcpu` is a valid descriptor owned exclusively by `vcpu_fd`.
        let vcpu_fd = unsafe { OwnedFd::from_raw_fd(raw_vcpu) };

        // SAFETY: `target` was populated by `KVM_ARM_PREFERRED_TARGET` and is 32 bytes.
        if unsafe {
            libc::ioctl(
                vcpu_fd.as_raw_fd(),
                ioctl_cmd(KVM_ARM_VCPU_INIT),
                target.as_ptr(),
            )
        } < 0
        {
            return Err(format!(
                "KVM_ARM_VCPU_INIT failed: {}",
                std::io::Error::last_os_error()
            ));
        }
        Ok("aarch64 vcpu initialized".to_owned())
    }

    #[cfg(target_arch = "x86_64")]
    fn init_ephemeral_vcpu(kvm_file: &File, vm_fd: &OwnedFd) -> Result<String, String> {
        // SAFETY: `KVM_CREATE_VCPU` with index 0 returns a new vCPU descriptor.
        let raw_vcpu = unsafe { libc::ioctl(vm_fd.as_raw_fd(), ioctl_cmd(KVM_CREATE_VCPU), 0) };
        if raw_vcpu < 0 {
            return Err(format!(
                "KVM_CREATE_VCPU failed: {}",
                std::io::Error::last_os_error()
            ));
        }
        // SAFETY: `raw_vcpu` is a valid descriptor owned exclusively by `_vcpu_fd`.
        let _vcpu_fd = unsafe { OwnedFd::from_raw_fd(raw_vcpu) };

        // SAFETY: `KVM_GET_VCPU_MMAP_SIZE` queries `kvm_run` shared page size with arg 0.
        let mmap_bytes =
            unsafe { libc::ioctl(kvm_file.as_raw_fd(), ioctl_cmd(KVM_GET_VCPU_MMAP_SIZE), 0) };
        if mmap_bytes <= 0 {
            return Err(format!(
                "KVM_GET_VCPU_MMAP_SIZE failed: {}",
                std::io::Error::last_os_error()
            ));
        }
        Ok(format!("x86_64 vcpu initialized, kvm_run={mmap_bytes}B"))
    }

    #[cfg(not(any(target_arch = "aarch64", target_arch = "x86_64")))]
    fn init_ephemeral_vcpu(_kvm_file: &File, _vm_fd: &OwnedFd) -> Result<String, String> {
        Err(format!(
            "unsupported KVM architecture {}",
            std::env::consts::ARCH
        ))
    }

    fn probe_storage_reflink(data_dir: &Path) -> CheckItem {
        if !data_dir.is_dir() {
            return CheckItem {
                name: "storage_reflink".to_owned(),
                status: CheckStatus::Fail,
                detail: format!(
                    "data directory {} does not exist; create and mount an XFS (reflink=1) volume",
                    data_dir.display()
                ),
            };
        }

        let fs_name = detect_filesystem_name(data_dir);
        let nonce = unique_nonce();
        let src_path = data_dir.join(format!(".yuling-doctor-src-{nonce}"));
        let dst_path = data_dir.join(format!(".yuling-doctor-dst-{nonce}"));

        struct TempCleanup<'a>(&'a Path, &'a Path);
        impl Drop for TempCleanup<'_> {
            fn drop(&mut self) {
                let _ = fs::remove_file(self.0);
                let _ = fs::remove_file(self.1);
            }
        }
        let _cleanup = TempCleanup(&src_path, &dst_path);

        let open_temp = |p: &Path| {
            OpenOptions::new()
                .read(true)
                .write(true)
                .create_new(true)
                .mode(0o600)
                .custom_flags(libc::O_NOFOLLOW | libc::O_CLOEXEC)
                .open(p)
        };

        let mut src_file = match open_temp(&src_path) {
            Ok(f) => f,
            Err(err) => {
                return CheckItem {
                    name: "storage_reflink".to_owned(),
                    status: CheckStatus::Fail,
                    detail: format!(
                        "data directory {} ({fs_name}) is not writable: {err}",
                        data_dir.display()
                    ),
                };
            }
        };

        let pattern = vec![0xA5_u8; 64 * 1024];
        if let Err(err) = src_file
            .write_all(&pattern)
            .and_then(|()| src_file.sync_all())
        {
            return CheckItem {
                name: "storage_reflink".to_owned(),
                status: CheckStatus::Fail,
                detail: format!("failed writing probe file in {}: {err}", data_dir.display()),
            };
        }

        let mut dst_file = match open_temp(&dst_path) {
            Ok(f) => f,
            Err(err) => {
                return CheckItem {
                    name: "storage_reflink".to_owned(),
                    status: CheckStatus::Fail,
                    detail: format!(
                        "failed creating clone target in {}: {err}",
                        data_dir.display()
                    ),
                };
            }
        };

        // SAFETY: `FICLONE` takes destination fd and source fd by integer value to share physical extents.
        let rc = unsafe {
            libc::ioctl(
                dst_file.as_raw_fd(),
                ioctl_cmd(FICLONE_IOCTL),
                src_file.as_raw_fd(),
            )
        };
        if rc < 0 {
            let err = std::io::Error::last_os_error();
            return CheckItem {
                name: "storage_reflink".to_owned(),
                status: CheckStatus::Fail,
                detail: format!(
                    "ioctl(FICLONE) unsupported on {} (fs={fs_name}): {err}; mount XFS formatted with -m reflink=1",
                    data_dir.display()
                ),
            };
        }

        let mut verify = Vec::new();
        if let Err(err) = dst_file.read_to_end(&mut verify) {
            return CheckItem {
                name: "storage_reflink".to_owned(),
                status: CheckStatus::Fail,
                detail: format!("failed reading cloned probe file: {err}"),
            };
        }
        if verify != pattern {
            return CheckItem {
                name: "storage_reflink".to_owned(),
                status: CheckStatus::Fail,
                detail: "FICLONE clone content mismatch".to_owned(),
            };
        }

        CheckItem {
            name: "storage_reflink".to_owned(),
            status: CheckStatus::Pass,
            detail: format!(
                "{} mounted on {fs_name}; O(1) ioctl(FICLONE) CoW clone verified (64 KiB)",
                data_dir.display()
            ),
        }
    }

    fn detect_filesystem_name(path: &Path) -> &'static str {
        let mut c_path = Vec::with_capacity(path.as_os_str().len() + 1);
        c_path.extend_from_slice(path.as_os_str().as_bytes());
        c_path.push(0);

        // SAFETY: `statfs` is zero-initialized and populated by the kernel for a NUL-terminated path.
        let mut stat: libc::statfs = unsafe { std::mem::zeroed() };
        // SAFETY: `c_path` is NUL-terminated and `stat` is a valid mutable `libc::statfs`.
        if unsafe { libc::statfs(c_path.as_ptr().cast::<libc::c_char>(), &raw mut stat) } != 0 {
            return "unknown";
        }
        let magic = stat.f_type as u64;
        match magic {
            0x5846_5342 => "xfs",
            0x9123_683E => "btrfs",
            0x0000_EF53 => "ext4",
            0x0102_1994 => "tmpfs",
            _ => "other",
        }
    }

    fn probe_userfaultfd() -> CheckItem {
        let opened = open_uffd_via_device().or_else(|_| open_uffd_via_syscall());
        let (uffd, source) = match opened {
            Ok(pair) => pair,
            Err(err) => {
                return CheckItem {
                    name: "userfaultfd".to_owned(),
                    status: CheckStatus::Fail,
                    detail: format!(
                        "userfaultfd unavailable ({err}); grant rw on /dev/userfaultfd or set sysctl vm.unprivileged_userfaultfd=1"
                    ),
                };
            }
        };

        let mut api = UffdioApi {
            api: UFFD_API_VERSION,
            features: 0,
            ioctls: 0,
        };
        // SAFETY: `UFFDIO_API` reads and writes `struct uffdio_api` on a fresh userfaultfd descriptor.
        let rc =
            unsafe { libc::ioctl(uffd.as_raw_fd(), ioctl_cmd(UFFDIO_API_IOCTL), &raw mut api) };
        if rc < 0 {
            return CheckItem {
                name: "userfaultfd".to_owned(),
                status: CheckStatus::Fail,
                detail: format!(
                    "UFFDIO_API handshake failed: {}",
                    std::io::Error::last_os_error()
                ),
            };
        }

        CheckItem {
            name: "userfaultfd".to_owned(),
            status: CheckStatus::Pass,
            detail: format!(
                "UFFD API 0x{:x} ready via {source} (features=0x{:x})",
                api.api, api.features
            ),
        }
    }

    fn open_uffd_via_device() -> Result<(OwnedFd, &'static str), std::io::Error> {
        let dev = OpenOptions::new()
            .read(true)
            .write(true)
            .open("/dev/userfaultfd")?;
        // SAFETY: `USERFAULTFD_IOC_NEW` creates a kernel-fault-capable userfaultfd with flags arg.
        let raw = unsafe {
            libc::ioctl(
                dev.as_raw_fd(),
                ioctl_cmd(USERFAULTFD_IOC_NEW),
                libc::O_CLOEXEC | libc::O_NONBLOCK,
            )
        };
        if raw < 0 {
            return Err(std::io::Error::last_os_error());
        }
        // SAFETY: `raw` is a new valid file descriptor returned by `USERFAULTFD_IOC_NEW`.
        Ok((unsafe { OwnedFd::from_raw_fd(raw) }, "/dev/userfaultfd"))
    }

    fn open_uffd_via_syscall() -> Result<(OwnedFd, &'static str), std::io::Error> {
        // SAFETY: Direct `SYS_userfaultfd` invocation returning a new descriptor or -1 on error.
        let raw =
            unsafe { libc::syscall(libc::SYS_userfaultfd, libc::O_CLOEXEC | libc::O_NONBLOCK) };
        if raw < 0 {
            return Err(std::io::Error::last_os_error());
        }
        let fd_i32 = i32::try_from(raw).map_err(|_| std::io::Error::other("invalid uffd fd"))?;
        // SAFETY: `fd_i32` is a freshly allocated descriptor owned exclusively by `OwnedFd`.
        Ok((unsafe { OwnedFd::from_raw_fd(fd_i32) }, "SYS_userfaultfd"))
    }

    fn probe_network_tun() -> CheckItem {
        let meta = match fs::metadata("/dev/net/tun") {
            Ok(m) => m,
            Err(err) => {
                return CheckItem {
                    name: "network_tun".to_owned(),
                    status: CheckStatus::Fail,
                    detail: format!("/dev/net/tun missing ({err}); load 'tun' kernel module"),
                };
            }
        };
        if !meta.file_type().is_char_device() {
            return CheckItem {
                name: "network_tun".to_owned(),
                status: CheckStatus::Fail,
                detail: "/dev/net/tun is not a character device".to_owned(),
            };
        }
        if let Err(err) = OpenOptions::new()
            .read(true)
            .write(true)
            .open("/dev/net/tun")
        {
            return CheckItem {
                name: "network_tun".to_owned(),
                status: CheckStatus::Fail,
                detail: format!("cannot open /dev/net/tun read-write: {err}"),
            };
        }

        let ip_forward = fs::read_to_string("/proc/sys/net/ipv4/ip_forward")
            .unwrap_or_default()
            .trim()
            .to_owned();
        if ip_forward == "1" {
            CheckItem {
                name: "network_tun".to_owned(),
                status: CheckStatus::Pass,
                detail: "/dev/net/tun accessible; net.ipv4.ip_forward=1".to_owned(),
            }
        } else {
            CheckItem {
                name: "network_tun".to_owned(),
                status: CheckStatus::Warn,
                detail: format!(
                    "/dev/net/tun accessible, but net.ipv4.ip_forward={ip_forward:?} (enable sysctl net.ipv4.ip_forward=1 for sandbox NAT)"
                ),
            }
        }
    }

    fn unique_nonce() -> String {
        let mut bytes = [0_u8; 8];
        if let Ok(mut urandom) = File::open("/dev/urandom") {
            let _ = urandom.read_exact(&mut bytes);
        }
        let pid = std::process::id();
        let mut hex = String::with_capacity(24);
        for b in bytes {
            use std::fmt::Write as _;
            let _ = write!(hex, "{b:02x}");
        }
        format!("{pid}-{hex}")
    }
}
