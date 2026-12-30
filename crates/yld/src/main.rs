//! 运行在 MicroVM 内部的极简静态 PID 1 客体守护进程（`yld`）。
//!
//! 目录分层：
//! - `main.rs`：入口层（处理 `--version` 并装配运行）；
//! - `daemon.rs`：核心运行层（平台无关的常驻主循环）；
//! - `session.rs`：协议会话层（与传输解耦的帧编解码与请求分发）；
//! - `platform/`：平台抽象（`GuestPlatform` Trait）与按 OS 划分的实现（`platform/linux/`）。

// 平台无关模块在 Linux 生产构建与 macOS 本地测试中均参与编译。
#[cfg(any(target_os = "linux", test))]
mod daemon;
#[cfg(any(target_os = "linux", test))]
mod platform;
#[cfg(any(target_os = "linux", test))]
mod session;

use std::env;

fn main() {
    // 宿主机安装脚本和诊断工具会通过 `--version` 探测版本，这里不进入 PID 1 校验逻辑。
    if env::args().any(|arg| arg == "--version" || arg == "-V") {
        println!("yld {}", env!("CARGO_PKG_VERSION"));
        return;
    }

    #[cfg(target_os = "linux")]
    {
        let mut platform = platform::LinuxPlatform::new();
        if let Err(err) = daemon::run(&mut platform, yl_proto::DEFAULT_VSOCK_PORT) {
            // PID 1 一旦退出会导致 Linux 内核触发 kernel panic，
            // 因此退出前把完整错误链打印到串口控制台（console.log），便于宿主机排障。
            eprintln!("yld: {err:#}");
            std::process::exit(1);
        }
    }

    #[cfg(not(target_os = "linux"))]
    {
        eprintln!("yld must run as PID 1 inside a Linux MicroVM");
        std::process::exit(1);
    }
}
