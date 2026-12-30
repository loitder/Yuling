//! Linux MicroVM 平台实现：将 PID 1 系统引导（`init`）与 `AF_VSOCK` 监听（`vsock`）
//! 装配到 [`GuestPlatform`] Trait 上。

mod init;
mod vsock;

use super::GuestPlatform;
use anyhow::{Context, Result, anyhow};
use std::os::unix::net::UnixStream;
use std::time::Duration;
use vsock::VsockListener;

/// 单条控制连接的读写超时上限，防止半开或异常连接永久占用 Guest 线程。
const STREAM_IO_TIMEOUT: Duration = Duration::from_secs(10);

/// Linux MicroVM 环境下的 [`GuestPlatform`] 实现。
pub struct LinuxPlatform {
    listener: Option<VsockListener>,
}

impl LinuxPlatform {
    /// 创建一个尚未执行引导的 Linux 平台实例（监听套接字在 `bootstrap` 阶段建立）。
    #[must_use]
    pub const fn new() -> Self {
        Self { listener: None }
    }
}

impl GuestPlatform for LinuxPlatform {
    type Stream = UnixStream;

    fn bootstrap(&mut self, port: u32) -> Result<()> {
        init::bootstrap()?;
        self.listener = Some(VsockListener::bind(port)?);
        Ok(())
    }

    fn reap_orphans(&mut self) {
        init::reap_orphans();
    }

    fn accept_timeout(&mut self, timeout: Duration) -> Result<Option<Self::Stream>> {
        let listener = self
            .listener
            .as_ref()
            .ok_or_else(|| anyhow!("vsock listener requested before bootstrap"))?;
        listener.accept_timeout(timeout)
    }

    fn configure_stream(&mut self, stream: &mut Self::Stream) -> Result<()> {
        stream
            .set_read_timeout(Some(STREAM_IO_TIMEOUT))
            .context("set vsock read timeout")?;
        stream
            .set_write_timeout(Some(STREAM_IO_TIMEOUT))
            .context("set vsock write timeout")?;
        Ok(())
    }
}
