//! 平台无关的 `yld` 常驻守护主循环。
//!
//! 通过静态分发泛型 `run<P: GuestPlatform>` 将「启动引导 → 孤儿回收 → 接收连接 → 派发会话」
//! 的主干控制流与具体操作系统实现解耦：
//! - 生产环境（Linux MicroVM）：由 `platform::LinuxPlatform` 对接 PID 1 与 `AF_VSOCK`；
//! - 本地测试（macOS / Linux）：可注入基于 `UnixStream::pair()` 的模拟平台，直接验证完整主循环。

use crate::platform::GuestPlatform;
use crate::session;
use anyhow::Result;
use std::time::Duration;

/// 每次等待新连接的 poll 超时：避免无限阻塞，确保主循环定期回收已退出的孤儿进程。
const ACCEPT_POLL_INTERVAL: Duration = Duration::from_millis(100);

/// 启动并运行 `yld` 常驻守护主循环（静态分发，零虚表与堆分配开销）。
pub fn run<P: GuestPlatform>(platform: &mut P, port: u32) -> Result<()> {
    // 1. 完成系统引导与端口监听。
    platform.bootstrap(port)?;

    // 打印就绪标记到串口日志，供宿主机排障与冒烟测试确认 Guest 初始化完成。
    eprintln!(
        "yld {} ready on vsock port {port}",
        env!("CARGO_PKG_VERSION")
    );

    // 2. 常驻主循环：每次操作由宿主机新建独立连接，天然支持并发多路复用。
    while platform.should_continue() {
        platform.reap_orphans();
        let Some(mut stream) = platform.accept_timeout(ACCEPT_POLL_INTERVAL)? else {
            continue;
        };
        if let Err(err) = platform.configure_stream(&mut stream) {
            eprintln!("yld stream setup error: {err:#}");
            continue;
        }
        // 不引入 tokio 运行时，直接用轻量 OS 线程处理单次连接，守住 ~530 KiB 静态体积与零后台 GC/调度开销。
        std::thread::spawn(move || {
            if let Err(err) = session::serve_stream(&mut stream) {
                eprintln!("yld session error: {err:#}");
            }
        });
    }

    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::VecDeque;
    use std::os::unix::net::UnixStream;
    use yl_proto::{
        DEFAULT_VSOCK_PORT, GuestEvent, GuestRequest, MAX_CONTROL_FRAME_BYTES,
        MAX_EVENT_FRAME_BYTES, read_frame, write_frame,
    };

    struct MockPlatform {
        bootstrapped_port: Option<u32>,
        reap_calls: usize,
        configured_streams: usize,
        // `None` 模拟一次 accept 超时，`Some(stream)` 模拟一条新入站连接。
        events: VecDeque<Option<UnixStream>>,
    }

    impl MockPlatform {
        fn new(events: Vec<Option<UnixStream>>) -> Self {
            Self {
                bootstrapped_port: None,
                reap_calls: 0,
                configured_streams: 0,
                events: VecDeque::from(events),
            }
        }
    }

    impl GuestPlatform for MockPlatform {
        type Stream = UnixStream;

        fn bootstrap(&mut self, port: u32) -> Result<()> {
            self.bootstrapped_port = Some(port);
            Ok(())
        }

        fn reap_orphans(&mut self) {
            self.reap_calls += 1;
        }

        fn accept_timeout(&mut self, _timeout: Duration) -> Result<Option<Self::Stream>> {
            Ok(self.events.pop_front().flatten())
        }

        fn configure_stream(&mut self, _stream: &mut Self::Stream) -> Result<()> {
            self.configured_streams += 1;
            Ok(())
        }

        fn should_continue(&self) -> bool {
            !self.events.is_empty()
        }
    }

    #[test]
    fn daemon_loop_bootstraps_reaps_across_timeouts_and_serves_multiple_connections() {
        let (mut client1, server1) = UnixStream::pair().expect("create first stream pair");
        let (mut client2, server2) = UnixStream::pair().expect("create second stream pair");

        write_frame(&mut client1, &GuestRequest::Ping, MAX_CONTROL_FRAME_BYTES)
            .expect("write ping");
        write_frame(
            &mut client2,
            &GuestRequest::Quiesce,
            MAX_CONTROL_FRAME_BYTES,
        )
        .expect("write quiesce");

        // 模拟：第 1 轮超时 -> 第 2 轮收连接1 -> 第 3 轮收连接2。
        let mut platform = MockPlatform::new(vec![None, Some(server1), Some(server2)]);
        run(&mut platform, DEFAULT_VSOCK_PORT)
            .expect("daemon loop should exit cleanly after draining mock events");

        assert_eq!(platform.bootstrapped_port, Some(DEFAULT_VSOCK_PORT));
        assert_eq!(platform.reap_calls, 3);
        assert_eq!(platform.configured_streams, 2);

        let reply1: GuestEvent =
            read_frame(&mut client1, MAX_EVENT_FRAME_BYTES).expect("read pong");
        assert_eq!(
            reply1,
            GuestEvent::Pong {
                version: env!("CARGO_PKG_VERSION").to_owned(),
                pid: 1,
            }
        );

        let reply2: GuestEvent = read_frame(&mut client2, MAX_EVENT_FRAME_BYTES).expect("read ack");
        assert_eq!(reply2, GuestEvent::Ack);
    }
}
