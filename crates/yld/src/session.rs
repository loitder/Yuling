//! 单条宿主机控制连接的帧编解码与请求路由模块。
//!
//! 本模块不绑定具体传输类型（核心入口 [`serve_stream`] 仅依赖 `Read + Write`），
//! 既供 Linux 真机通过 `AF_VSOCK` 驱动，也允许在 macOS 本地直接用 `UnixStream::pair()` 做单元测试。

use anyhow::{Context, Result};
use std::io::{Read, Write};
use yl_proto::{
    GuestErrorCode, GuestEvent, GuestRequest, MAX_CONTROL_FRAME_BYTES, MAX_EVENT_FRAME_BYTES,
    read_frame, write_frame,
};

/// 从 `stream` 读取一帧有界 [`GuestRequest`]，分发处理后回写 [`GuestEvent`] 响应帧。
pub fn serve_stream<S: Read + Write>(stream: &mut S) -> Result<()> {
    let request: GuestRequest =
        read_frame(stream, MAX_CONTROL_FRAME_BYTES).context("decode guest control request")?;
    let response = dispatch(request);
    write_frame(stream, &response, MAX_EVENT_FRAME_BYTES).context("encode guest event response")?;
    Ok(())
}

/// 按控制请求类型分发执行；M1.2 起流式 `Exec` / PTY / 文件操作将在此接入独立子模块。
fn dispatch(request: GuestRequest) -> GuestEvent {
    match request {
        // 宿主机冷启动探活与健康检查：确认 Guest PID 1 就绪并核对版本。
        GuestRequest::Ping => GuestEvent::Pong {
            version: env!("CARGO_PKG_VERSION").to_owned(),
            pid: 1,
        },
        // M2 快照生命周期钩子：当前返回 Ack 占位，后续接入刷盘、断外链、校时与熵重播。
        GuestRequest::Quiesce | GuestRequest::PostRestore { .. } => GuestEvent::Ack,
        // 未实现的命令返回结构化错误而非断开或崩溃，确保沙箱保持存活。
        GuestRequest::ExecStart { .. } | GuestRequest::ExecSignal { .. } | _ => GuestEvent::Error {
            code: GuestErrorCode::Unimplemented,
            message: "streaming command execution lands in milestone M1".to_owned(),
        },
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::net::UnixStream;

    fn roundtrip(req: &GuestRequest) -> GuestEvent {
        let (mut client, mut server) = UnixStream::pair().expect("create unix stream pair");
        write_frame(&mut client, req, MAX_CONTROL_FRAME_BYTES).expect("write client request");
        serve_stream(&mut server).expect("serve request");
        read_frame(&mut client, MAX_EVENT_FRAME_BYTES).expect("read server response")
    }

    #[test]
    fn ping_returns_pong_with_pid1() {
        assert_eq!(
            roundtrip(&GuestRequest::Ping),
            GuestEvent::Pong {
                version: env!("CARGO_PKG_VERSION").to_owned(),
                pid: 1,
            }
        );
    }

    #[test]
    fn lifecycle_hooks_return_ack_and_unimplemented_exec_preserves_session_contract() {
        assert_eq!(roundtrip(&GuestRequest::Quiesce), GuestEvent::Ack);
        assert_eq!(
            roundtrip(&GuestRequest::PostRestore {
                generation_id: "0123456789abcdef0123456789abcdef".to_owned(),
            }),
            GuestEvent::Ack
        );

        let reply = roundtrip(&GuestRequest::ExecStart {
            exec_id: "exec-1".to_owned(),
            argv: vec!["/bin/sh".to_owned(), "-c".to_owned(), "echo hi".to_owned()],
            cwd: "/".to_owned(),
            env: Vec::new(),
        });
        assert!(
            matches!(
                reply,
                GuestEvent::Error {
                    code: GuestErrorCode::Unimplemented,
                    ..
                }
            ),
            "expected Unimplemented error, got {reply:?}"
        );
    }
}
