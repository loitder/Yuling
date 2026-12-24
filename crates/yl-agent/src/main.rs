//! Minimal static PID 1 guest daemon listening on `virtio-vsock` inside a MicroVM.

use std::env;

fn main() {
    if env::args().any(|arg| arg == "--version" || arg == "-V") {
        println!("yl-agent {}", env!("CARGO_PKG_VERSION"));
        return;
    }

    #[cfg(target_os = "linux")]
    {
        if let Err(err) = linux::run() {
            eprintln!("yl-agent: {err:#}");
            std::process::exit(1);
        }
    }

    #[cfg(not(target_os = "linux"))]
    {
        eprintln!("yl-agent must run as PID 1 inside a Linux MicroVM");
        std::process::exit(1);
    }
}

#[cfg(target_os = "linux")]
mod linux {
    use anyhow::{Context, Result, bail};
    use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
    use std::os::unix::net::UnixStream;
    use std::time::Duration;
    use yl_proto::{
        AgentErrorCode, DEFAULT_VSOCK_PORT, GuestEvent, GuestRequest, MAX_CONTROL_FRAME_BYTES,
        MAX_EVENT_FRAME_BYTES, read_frame, write_frame,
    };

    /// Runs the PID 1 `AF_VSOCK` accept loop and reaps orphaned guest processes.
    pub fn run() -> Result<()> {
        // SAFETY: `getpid` and `geteuid` are thread-safe read-only Linux syscalls with no pointers.
        let (pid, euid) = unsafe { (libc::getpid(), libc::geteuid()) };
        if pid != 1 || euid != 0 {
            bail!("refusing to run outside guest PID 1 root boundary (pid={pid}, euid={euid})");
        }

        // SAFETY: Creates a non-blocking stream socket in the `AF_VSOCK` domain; checked for -1 below.
        let raw_fd = unsafe {
            libc::socket(
                libc::AF_VSOCK,
                libc::SOCK_STREAM | libc::SOCK_CLOEXEC | libc::SOCK_NONBLOCK,
                0,
            )
        };
        if raw_fd == -1 {
            return Err(std::io::Error::last_os_error()).context("create AF_VSOCK listener");
        }
        // SAFETY: `raw_fd` is a newly created valid descriptor owned exclusively by `listener`.
        let listener = unsafe { OwnedFd::from_raw_fd(raw_fd) };

        // SAFETY: `sockaddr_vm` is a plain C struct of integer and padding fields; zeroing is valid.
        let mut addr: libc::sockaddr_vm = unsafe { std::mem::zeroed() };
        addr.svm_family = libc::AF_VSOCK as _;
        addr.svm_port = DEFAULT_VSOCK_PORT;
        addr.svm_cid = libc::VMADDR_CID_ANY;

        // SAFETY: `addr` points to an initialized `sockaddr_vm` of `size_of_val(&addr)` bytes.
        let bind_rc = unsafe {
            libc::bind(
                listener.as_raw_fd(),
                (&raw const addr).cast::<libc::sockaddr>(),
                std::mem::size_of_val(&addr) as _,
            )
        };
        if bind_rc == -1 {
            return Err(std::io::Error::last_os_error()).context("bind AF_VSOCK port");
        }

        // SAFETY: `listener` is a bound stream socket descriptor.
        if unsafe { libc::listen(listener.as_raw_fd(), 64) } == -1 {
            return Err(std::io::Error::last_os_error()).context("listen on AF_VSOCK");
        }

        eprintln!(
            "yl-agent {} ready on vsock port {DEFAULT_VSOCK_PORT}",
            env!("CARGO_PKG_VERSION")
        );

        loop {
            reap_orphans();
            let mut pfd = libc::pollfd {
                fd: listener.as_raw_fd(),
                events: libc::POLLIN,
                revents: 0,
            };
            // SAFETY: `pfd` is a valid single-element `pollfd` stack struct.
            let ready = unsafe { libc::poll(&raw mut pfd, 1, 100) };
            if ready == 0 {
                continue;
            }
            if ready == -1 {
                let err = std::io::Error::last_os_error();
                if err.kind() == std::io::ErrorKind::Interrupted {
                    continue;
                }
                return Err(err).context("poll AF_VSOCK listener");
            }

            // SAFETY: Accepts a new client fd with `SOCK_CLOEXEC` and no peer address buffer.
            let conn_fd = unsafe {
                libc::accept4(
                    listener.as_raw_fd(),
                    std::ptr::null_mut(),
                    std::ptr::null_mut(),
                    libc::SOCK_CLOEXEC,
                )
            };
            if conn_fd == -1 {
                continue;
            }

            // SAFETY: `conn_fd` is a fresh connected stream socket; `UnixStream` uses generic fd read/write.
            let stream = unsafe { UnixStream::from_raw_fd(conn_fd) };
            std::thread::spawn(move || {
                if let Err(err) = serve_connection(stream) {
                    eprintln!("yl-agent session error: {err:#}");
                }
            });
        }
    }

    fn serve_connection(mut stream: UnixStream) -> Result<()> {
        stream.set_read_timeout(Some(Duration::from_secs(10)))?;
        stream.set_write_timeout(Some(Duration::from_secs(10)))?;

        let request: GuestRequest = read_frame(&mut stream, MAX_CONTROL_FRAME_BYTES)
            .context("decode guest control request")?;
        let response = match request {
            GuestRequest::Ping => GuestEvent::Pong {
                agent_version: env!("CARGO_PKG_VERSION").to_owned(),
                pid: 1,
            },
            GuestRequest::Quiesce | GuestRequest::PostRestore { .. } => GuestEvent::Ack,
            GuestRequest::ExecStart { .. } | GuestRequest::ExecSignal { .. } | _ => {
                GuestEvent::Error {
                    code: AgentErrorCode::Unimplemented,
                    message: "streaming command execution lands in milestone M1".to_owned(),
                }
            }
        };
        write_frame(&mut stream, &response, MAX_EVENT_FRAME_BYTES)
            .context("encode guest event response")?;
        Ok(())
    }

    fn reap_orphans() {
        // SAFETY: Non-blocking `waitpid(-1, NULL, WNOHANG)` reaps any terminated child process.
        while unsafe { libc::waitpid(-1, std::ptr::null_mut(), libc::WNOHANG) } > 0 {}
    }
}
