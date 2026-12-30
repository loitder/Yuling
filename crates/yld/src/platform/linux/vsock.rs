//! Linux `AF_VSOCK` 流式监听器的安全封装。
//!
//! Rust 标准库目前未内置 `AF_VSOCK` 类型，因此将原始 `socket`/`bind`/`listen`/`poll`/`accept4`
//! 系统调用集中收口在本模块内，对外只暴露带所有权管理（`OwnedFd`）和超时控制的安全 API。

use anyhow::{Context, Result};
use std::io;
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::os::unix::net::UnixStream;
use std::time::Duration;

/// 内核未 accept 连接队列上限，足以承载同一沙箱内的并发 Exec / Ping 请求突发。
const LISTEN_BACKLOG: libc::c_int = 64;

/// 持有 `AF_VSOCK` 监听文件描述符（`Drop` 时由 `OwnedFd` 自动 `close`）。
pub struct VsockListener {
    fd: OwnedFd,
}

impl VsockListener {
    /// 创建、绑定并监听本 MicroVM 的 `AF_VSOCK` 指定端口。
    pub fn bind(port: u32) -> Result<Self> {
        // 使用 `SOCK_CLOEXEC` 防止后续派生用户命令子进程时意外继承监听 fd；
        // 使用 `SOCK_NONBLOCK` 配合 `poll(2)` 实现可超时的非阻塞等待。
        // SAFETY: Creates a non-blocking stream socket in `AF_VSOCK`; checked for -1 below.
        let raw_fd = unsafe {
            libc::socket(
                libc::AF_VSOCK,
                libc::SOCK_STREAM | libc::SOCK_CLOEXEC | libc::SOCK_NONBLOCK,
                0,
            )
        };
        if raw_fd == -1 {
            return Err(io::Error::last_os_error()).context("create AF_VSOCK listener");
        }
        // 立即交给 `OwnedFd` 托管，后续 `bind` 或 `listen` 若失败会自动释放 fd，无泄漏风险。
        // SAFETY: `raw_fd` is a newly created valid descriptor owned exclusively by `fd`.
        let fd = unsafe { OwnedFd::from_raw_fd(raw_fd) };

        // `VMADDR_CID_ANY` 表示接受绑定给当前 Guest 任意 CID 的入站连接（无需硬编码 CID）。
        // SAFETY: `sockaddr_vm` is a plain C struct of integer/padding fields; zeroing is valid.
        let mut addr: libc::sockaddr_vm = unsafe { std::mem::zeroed() };
        addr.svm_family = libc::AF_VSOCK as _;
        addr.svm_port = port;
        addr.svm_cid = libc::VMADDR_CID_ANY;

        // SAFETY: `addr` points to an initialized `sockaddr_vm` of `size_of_val(&addr)` bytes.
        let bind_rc = unsafe {
            libc::bind(
                fd.as_raw_fd(),
                (&raw const addr).cast::<libc::sockaddr>(),
                std::mem::size_of_val(&addr) as _,
            )
        };
        if bind_rc == -1 {
            return Err(io::Error::last_os_error())
                .with_context(|| format!("bind AF_VSOCK port {port}"));
        }

        // SAFETY: `fd` is a bound stream socket descriptor.
        if unsafe { libc::listen(fd.as_raw_fd(), LISTEN_BACKLOG) } == -1 {
            return Err(io::Error::last_os_error())
                .with_context(|| format!("listen on AF_VSOCK port {port}"));
        }

        Ok(Self { fd })
    }

    /// 在 `timeout` 时间内等待一条来自宿主机的新连接；超时或被信号中断（`EINTR`）时返回 `Ok(None)`。
    pub fn accept_timeout(&self, timeout: Duration) -> Result<Option<UnixStream>> {
        let timeout_ms = i32::try_from(timeout.as_millis()).unwrap_or(i32::MAX);
        let mut pfd = libc::pollfd {
            fd: self.fd.as_raw_fd(),
            events: libc::POLLIN,
            revents: 0,
        };
        // SAFETY: `pfd` is a valid single-element `pollfd` stack struct.
        let ready = unsafe { libc::poll(&raw mut pfd, 1, timeout_ms) };
        if ready == 0 {
            return Ok(None);
        }
        if ready == -1 {
            let err = io::Error::last_os_error();
            // PID 1 会频繁收到子进程退出的 `SIGCHLD` 从而打断 `poll`，这是正常现象，直接重试即可。
            if err.kind() == io::ErrorKind::Interrupted {
                return Ok(None);
            }
            return Err(err).context("poll AF_VSOCK listener");
        }

        // `accept4` 一步到位给新连接打上 `SOCK_CLOEXEC`（原子设置，避免多线程 exec 竞态泄漏 fd），
        // 且新连接默认为阻塞模式，方便工作线程直接进行同步帧读写与超时设置。
        // SAFETY: Accepts a new client fd with `SOCK_CLOEXEC` and no peer address buffer.
        let conn_fd = unsafe {
            libc::accept4(
                self.fd.as_raw_fd(),
                std::ptr::null_mut(),
                std::ptr::null_mut(),
                libc::SOCK_CLOEXEC,
            )
        };
        if conn_fd == -1 {
            let err = io::Error::last_os_error();
            if matches!(
                err.kind(),
                io::ErrorKind::WouldBlock | io::ErrorKind::Interrupted
            ) {
                return Ok(None);
            }
            return Err(err).context("accept AF_VSOCK connection");
        }

        // `UnixStream` 在读写和设置 `SO_RCVTIMEO`/`SO_SNDTIMEO` 超时时仅依赖通用流式套接字 fd，
        // 直接复用它可以零额外依赖地获得标准库 `Read`/`Write` 和超时能力。
        // SAFETY: `conn_fd` is a fresh connected stream socket; `UnixStream` handles fd read/write.
        Ok(Some(unsafe { UnixStream::from_raw_fd(conn_fd) }))
    }
}
