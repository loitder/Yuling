//! 平台抽象与具体操作系统实现层。
//!
//! - 本文件定义平台无关的 [`GuestPlatform`] Trait；
//! - 具体 OS 实现按平台名放在子目录中（当前为 `linux/`），职责边界一目了然。

#[cfg(target_os = "linux")]
mod linux;

#[cfg(target_os = "linux")]
pub use linux::LinuxPlatform;

use anyhow::Result;
use std::io::{Read, Write};
use std::time::Duration;

/// 客体守护进程依赖的底层操作系统与传输能力抽象。
pub trait GuestPlatform {
    /// 单条已建立的宿主机控制流（可跨线程移交给会话工作线程）。
    type Stream: Read + Write + Send + 'static;

    /// 完成 PID 1 启动引导（边界校验、伪文件系统挂载、控制台兜底）并在指定端口开启监听。
    fn bootstrap(&mut self, port: u32) -> Result<()>;

    /// 非阻塞回收已退出的孤儿进程。
    fn reap_orphans(&mut self);

    /// 在 `timeout` 内等待一条新的宿主机连接；超时或被信号中断时返回 `Ok(None)`。
    fn accept_timeout(&mut self, timeout: Duration) -> Result<Option<Self::Stream>>;

    /// 为新接收的连接配置底层参数（如读写超时）；默认无额外操作。
    fn configure_stream(&mut self, _stream: &mut Self::Stream) -> Result<()> {
        Ok(())
    }

    /// 决定主循环是否继续运行；生产环境常驻返回 `true`，测试可据此优雅退出。
    fn should_continue(&self) -> bool {
        true
    }
}
