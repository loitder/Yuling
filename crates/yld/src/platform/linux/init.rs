//! Guest PID 1 启动引导模块：
//! 1. 强制校验 PID 1 + root 边界，防止误在宿主机执行破坏宿主挂载表；
//! 2. 幂等挂载 Linux 运行必需的伪文件系统（`/proc`、`/sys`、`/dev`、`/run`、`/tmp` 等）；
//! 3. 兜底将 stdio 绑定到 `/dev/console`，保证串口能看到启动与错误日志；
//! 4. 提供非阻塞孤儿进程回收（Linux 规定所有父进程先退出的进程都会过继给 PID 1）。

use anyhow::{Context, Result, bail};
use std::ffi::CStr;
use std::fs;

/// 挂载失败时的处理策略。
#[derive(Copy, Clone, Debug, PartialEq, Eq)]
enum MountPolicy {
    /// 系统正常运行强依赖的挂载点，失败直接中止启动并报错。
    Required,
    /// 可选增强特性（如部分极简内核未开启的 devpts / cgroup2），失败仅打告警日志、不阻塞启动。
    BestEffort,
}

/// 单个伪文件系统挂载项描述。
struct PseudoMount {
    /// 传给 `mount(2)` 的 source 名称（伪文件系统通常与类型同名）。
    source: &'static CStr,
    /// 挂载目录路径（用于 `create_dir_all` 与错误日志）。
    target: &'static str,
    /// 同上，NUL 结尾 C 字符串形式，直接传给 `libc::mount` 避免运行期分配。
    target_c: &'static CStr,
    /// 内核文件系统类型（`proc`、`sysfs`、`tmpfs` 等）。
    fstype: &'static CStr,
    /// 安全挂载标志（如禁止 suid、禁止执行、禁止设备节点）。
    flags: libc::c_ulong,
    /// 传给内核驱动的可选挂载选项（如 `mode=1777`）。
    data: Option<&'static CStr>,
    /// 失败时的容错级别。
    policy: MountPolicy,
}

/// Guest 启动时按顺序挂载的伪文件系统清单。
///
/// 注意顺序依赖：
/// - `/dev` 必须在 `/dev/pts` 之前挂载（`/dev/pts` 建在 `devtmpfs` 之上）；
/// - `/sys` 必须在 `/sys/fs/cgroup` 之前挂载（`/sys/fs/cgroup` 位于 `sysfs` 之下）。
const GUEST_MOUNTS: &[PseudoMount] = &[
    PseudoMount {
        source: c"proc",
        target: "/proc",
        target_c: c"/proc",
        fstype: c"proc",
        flags: libc::MS_NOSUID | libc::MS_NOEXEC | libc::MS_NODEV,
        data: None,
        policy: MountPolicy::Required,
    },
    PseudoMount {
        source: c"sysfs",
        target: "/sys",
        target_c: c"/sys",
        fstype: c"sysfs",
        flags: libc::MS_NOSUID | libc::MS_NOEXEC | libc::MS_NODEV,
        data: None,
        policy: MountPolicy::Required,
    },
    PseudoMount {
        source: c"devtmpfs",
        target: "/dev",
        target_c: c"/dev",
        fstype: c"devtmpfs",
        flags: libc::MS_NOSUID,
        data: Some(c"mode=0755"),
        policy: MountPolicy::Required,
    },
    PseudoMount {
        // 为后续 M1.2 交互式 PTY 会话预备伪终端设备目录。
        source: c"devpts",
        target: "/dev/pts",
        target_c: c"/dev/pts",
        fstype: c"devpts",
        flags: libc::MS_NOSUID | libc::MS_NOEXEC,
        data: Some(c"mode=0620"),
        policy: MountPolicy::BestEffort,
    },
    PseudoMount {
        source: c"tmpfs",
        target: "/run",
        target_c: c"/run",
        fstype: c"tmpfs",
        flags: libc::MS_NOSUID | libc::MS_NODEV,
        data: Some(c"mode=0755"),
        policy: MountPolicy::Required,
    },
    PseudoMount {
        // 1777（带 sticky bit）对齐标准 Linux `/tmp` 权限模型。
        source: c"tmpfs",
        target: "/tmp",
        target_c: c"/tmp",
        fstype: c"tmpfs",
        flags: libc::MS_NOSUID | libc::MS_NODEV,
        data: Some(c"mode=1777"),
        policy: MountPolicy::Required,
    },
    PseudoMount {
        // 为后续 M1.2 单命令独立 cgroup2 超时强杀（不波及沙箱本身）预备控制组根。
        source: c"cgroup2",
        target: "/sys/fs/cgroup",
        target_c: c"/sys/fs/cgroup",
        fstype: c"cgroup2",
        flags: libc::MS_NOSUID | libc::MS_NOEXEC | libc::MS_NODEV,
        data: None,
        policy: MountPolicy::BestEffort,
    },
];

/// 执行 PID 1 完整启动引导：校验运行边界、挂载伪文件系统、并确保串口 stdio 可用。
pub fn bootstrap() -> Result<()> {
    verify_pid1_root()?;
    mount_pseudo_filesystems()?;
    attach_console_if_detached();
    Ok(())
}

/// 以非阻塞方式回收所有已退出但尚未被父进程 `wait` 的孤儿进程，防止僵尸进程堆积耗尽 PID。
pub fn reap_orphans() {
    // SAFETY: Non-blocking `waitpid(-1, NULL, WNOHANG)` reaps any terminated child process.
    while unsafe { libc::waitpid(-1, std::ptr::null_mut(), libc::WNOHANG) } > 0 {}
}

/// 强制校验当前进程必须是 MicroVM 内的 PID 1 且具备 root 权限，避免误在宿主机执行。
fn verify_pid1_root() -> Result<()> {
    // SAFETY: `getpid` and `geteuid` are thread-safe read-only Linux syscalls with no pointers.
    let (pid, euid) = unsafe { (libc::getpid(), libc::geteuid()) };
    if pid != 1 || euid != 0 {
        bail!("refusing to run outside guest PID 1 root boundary (pid={pid}, euid={euid})");
    }
    Ok(())
}

/// 按序幂等挂载 [`GUEST_MOUNTS`] 中的伪文件系统。
fn mount_pseudo_filesystems() -> Result<()> {
    for spec in GUEST_MOUNTS {
        // 若 rootfs 模板未预先建好目录（例如 `/dev/pts` 在新挂载的 devtmpfs 上默认不存在），先自动创建。
        if let Err(err) = fs::create_dir_all(spec.target) {
            match spec.policy {
                MountPolicy::Required => {
                    return Err(err).with_context(|| format!("create mountpoint {}", spec.target));
                }
                MountPolicy::BestEffort => {
                    eprintln!("yld: optional mountpoint {} skipped: {err}", spec.target);
                    continue;
                }
            }
        }

        let data_ptr = spec
            .data
            .map_or(std::ptr::null(), |d| d.as_ptr().cast::<libc::c_void>());
        // SAFETY: `source`, `target_c`, `fstype`, and optional `data` are static NUL-terminated C strings.
        let rc = unsafe {
            libc::mount(
                spec.source.as_ptr(),
                spec.target_c.as_ptr(),
                spec.fstype.as_ptr(),
                spec.flags,
                data_ptr,
            )
        };
        if rc == 0 {
            continue;
        }

        let err = std::io::Error::last_os_error();
        // 开启 `CONFIG_DEVTMPFS_MOUNT=y` 的内核在进入 `/sbin/init` 前就会自动挂好 `/dev`，
        // 再次挂载返回 `EBUSY` 属于正常幂等情况，直接视为成功跳过。
        if err.raw_os_error() == Some(libc::EBUSY) {
            continue;
        }

        match spec.policy {
            MountPolicy::Required => {
                return Err(err).with_context(|| {
                    format!("mount {} on {}", spec.fstype.to_string_lossy(), spec.target)
                });
            }
            MountPolicy::BestEffort => {
                eprintln!(
                    "yld: optional mount {} on {} skipped: {err}",
                    spec.fstype.to_string_lossy(),
                    spec.target
                );
            }
        }
    }
    Ok(())
}

/// 若内核启动 `/sbin/init` 前未自动打开 `/dev/console`（例如内核未启用 `DEVTMPFS_MOUNT`），
/// 在我们挂好 `/dev` 后手动将 fd 0/1/2 重定向到 `/dev/console`，避免 `yld` 日志丢失。
fn attach_console_if_detached() {
    // 只要 stderr(fd 2) 已经有效，说明内核已帮 PID 1 接好控制台，直接返回。
    // SAFETY: `F_GETFD` is a read-only descriptor check with no pointer arguments.
    if unsafe { libc::fcntl(libc::STDERR_FILENO, libc::F_GETFD) } != -1 {
        return;
    }

    // 以 `O_NOCTTY` 打开 `/dev/console`，避免把控制台设为控制终端引起意外信号中断。
    // SAFETY: `c"/dev/console"` is a static NUL-terminated path opened without controlling tty.
    let fd = unsafe {
        libc::open(
            c"/dev/console".as_ptr(),
            libc::O_RDWR | libc::O_NOCTTY | libc::O_CLOEXEC,
        )
    };
    if fd < 0 {
        return;
    }

    // 将新打开的控制台 fd 复制到标准输入(0)、标准输出(1)、标准错误(2)，并关闭多余原 fd。
    // SAFETY: `fd` is a valid open descriptor; `dup2` duplicates it onto stdio slots 0/1/2.
    unsafe {
        let _ = libc::dup2(fd, libc::STDIN_FILENO);
        let _ = libc::dup2(fd, libc::STDOUT_FILENO);
        let _ = libc::dup2(fd, libc::STDERR_FILENO);
        if fd > libc::STDERR_FILENO {
            let _ = libc::close(fd);
        }
    }
}
