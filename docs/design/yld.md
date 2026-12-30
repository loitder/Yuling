# `crates/yld` 与 `crates/yl-proto` 详细设计：Guest PID 1 与带外通信

> **所属仓库路径**：`crates/yld/` · `crates/yl-proto/`  
> **当前范围**：M1.1（PID 1 伪文件系统引导 + `AF_VSOCK :9000` `Ping -> Pong` 真实 MicroVM 跑通）  
> **演进目标**：M1.2（多路流式并发 `Exec` + 单命令 `cgroup2` 隔离超时强杀 + PTY + 文件操作）、M2（`Quiesce` + `PostRestore` 熵重播与 `ptp_kvm` 校时）  
> **关联文档**：[M1.1 设计总览](README.md) · [总体架构（v2.0）](../architecture.md) · [ADR-002](../api-design.md)

---

## 一、定位与工程红线

`yld` 是运行在每个 MicroVM 内部的 **PID 1 客体守护进程**（`/sbin/init`），承担宿主机对沙箱的带外控制面入口：

1. **极小静态二进制**：静态编译为 `musl`（当前 `~520 KiB`），**不引入 `tokio`、`ttrpc`、`hyper` 或任何动态库依赖**，常驻内存 `<2 MiB`，零 GC 后台脏页（保障 M2 快照恢复与增量脏页极小）。
2. **带外 `virtio-vsock` 通道**：监听 `AF_VSOCK` 端口 `9000`（`VMADDR_CID_ANY`），彻底不依赖 Guest 内部 `eth0` 网络栈；即使沙箱内用户误删路由表、改坏 iptables 或运行 `dockerd`，宿主仍可稳定控管与清理。
3. **严格边界校验**：必须运行在 `pid == 1 && euid == 0` 边界内，防止误在宿主机直接启动造成系统状态破坏。

---

## 二、M1.1 PID 1 启动引导设计

当前 [crates/yld/src/main.rs](../../crates/yld/src/main.rs) 已实现 `pid == 1` 校验、`AF_VSOCK :9000` 非阻塞 `poll` 循环、每连接线程派发与 `waitpid(-1, WNOHANG)` 孤儿回收。但在真实 Linux 内核将控制权交接给 `/sbin/init` 时，用户态启动时尚未挂载任何伪文件系统，M1.1 必须补齐最小系统引导：

```mermaid
flowchart TD
    A["Kernel execve /sbin/init (yld)"] --> B["校验 pid == 1 && euid == 0"]
    B --> C["幂等挂载基础伪文件系统\n/proc (proc)\n/sys (sysfs)\n/dev (devtmpfs, 容忍 EBUSY)\n/run (tmpfs)\n/tmp (tmpfs)"]
    C --> D["准备 /dev/pts 与 /sys/fs/cgroup 目录挂载\n(M1.1 最佳努力, 为 M1.2 cgroup2/PTY 铺路)"]
    D --> E["创建 AF_VSOCK SOCK_STREAM 监听 :9000\n(SOCK_CLOEXEC | SOCK_NONBLOCK)"]
    E --> F["输出启动就绪日志至串口控制台\nyld 0.1.0 ready on vsock port 9000"]
    F --> G["主循环: poll(100ms) + accept4 + reap_orphans()"]
```

### 伪文件系统挂载细节

1. **挂载表（按严格顺序执行）**：

| 挂载点 | 文件系统类型 | 挂载标志 (`MS_*`) | 数据选项 | 失败策略 |
| :--- | :--- | :--- | :--- | :--- |
| `/proc` | `proc` | `MS_NOSUID \| MS_NOEXEC \| MS_NODEV` | 无 | **必选**（失败退出，便于暴露镜像缺陷） |
| `/sys` | `sysfs` | `MS_NOSUID \| MS_NOEXEC \| MS_NODEV` | 无 | **必选** |
| `/dev` | `devtmpfs` | `MS_NOSUID` | `mode=0755` | 容忍 `EBUSY`（内核可能已通过 `CONFIG_DEVTMPFS_MOUNT` 自动挂载） |
| `/dev/pts` | `devpts` | `MS_NOSUID \| MS_NOEXEC` | `gid=5,mode=0620` | 幂等建目录后挂载，容忍 `EBUSY`（M1.2 PTY 必需） |
| `/run` | `tmpfs` | `MS_NOSUID \| MS_NODEV` | `mode=0755` | 幂等建目录后挂载，容忍 `EBUSY` |
| `/tmp` | `tmpfs` | `MS_NOSUID \| MS_NODEV` | `mode=1777` | 幂等建目录后挂载，容忍 `EBUSY` |
| `/sys/fs/cgroup` | `cgroup2` | `MS_NOSUID \| MS_NOEXEC \| MS_NODEV` | 无 | M1.1 若内核支持则挂载，不支持（`ENODEV`）仅打告警日志，不阻塞 M1.1 启动 |

2. **目录自动补建**：调用 `libc::mount` 前先 `fs::create_dir_all(target)`（容忍只读 rootfs 场景下的 `EEXIST`），保证即使极简模板遗漏子目录也不会崩溃。
3. **环境变量基线**：PID 1 启动时补齐基础环境（如 `PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`），确保 M1.2 派生的子进程行为一致。
4. **串口日志与排障**：Firecracker 启动参数指定 `console=ttyS0` 时，内核会将 `/dev/console` 自动绑定为 PID 1 的 fd `0/1/2`（若内核未自动挂载/绑定，则由 `attach_console_if_detached()` 兜底绑定 `/dev/console`）；`yld` 的关键生命周期日志（挂载异常、vsock 监听就绪、连接异常）直接写入 `stderr`，宿主机在 `<runtime_dir>/console.log` 中即可一览无余。

---

## 三、`AF_VSOCK` 通信与 `crates/yl-proto` 帧契约

### 3.1 帧格式（已落地于 [crates/yl-proto/src/lib.rs](../../crates/yl-proto/src/lib.rs)）

```text
+-------------------------------+------------------------------------+
| 4 bytes: Big-Endian u32 Len N | N bytes: UTF-8 JSON Payload        |
+-------------------------------+------------------------------------+
```

- **强制尺寸上限（先校验、后分配）**：
  - 控制请求帧：`MAX_CONTROL_FRAME_BYTES = 256 KiB`；
  - 事件/输出帧：`MAX_EVENT_FRAME_BYTES = 1 MiB`；
  - `N == 0` 或 `N > limit` 直接返回 `FrameError::FrameTooLarge`，防止恶意或损坏帧触发 Guest/Host OOM。
- **M1.1 有效载荷**：
  - 请求：`GuestRequest::Ping` → `{"type":"ping"}`；
  - 响应：`GuestEvent::Pong { version, pid: 1 }` → `{"type":"pong","version":"0.1.0","pid":1}`；
  - `GuestRequest::Quiesce` / `GuestRequest::PostRestore { .. }` → `GuestEvent::Ack`；
  - `GuestRequest::ExecStart` / `ExecSignal` → M1.1 继续返回 `GuestEvent::Error { code: Unimplemented, ... }`，不破坏沙箱存活。

### 3.2 连接模型与超时防护

- 每个并发操作由宿主经 Firecracker `vsock.sock` 发起独立 `CONNECT 9000\n` 流（天然多路复用，不引入手写应用层多路复用器）；
- M1.1 单连接读写超时设为 `10s`，避免半开连接永久占住线程；
- 宿主异步侧（`yl-vmm` / `yl-shim`）使用与 `yl-proto` 完全一致的 4B-BE 帧编解码（新增极简异步 helper 或 `write_frame_async` / `read_frame_async`，防止阻塞 Tokio worker，且不给 `yl-proto` 默认引入 `tokio` 依赖——可通过可选 `tokio` feature gate 实现，保持 `yld` 零 `tokio` 依赖！）。

> [!TIP]
> **保持 `yld` 零 `tokio` 依赖的技巧**：若为 `crates/yl-proto` 增加异步帧读写函数，必须放在 `#[cfg(feature = "tokio")]` 特性门控下（遵循 `rust-best-practices` 的 bare feature 命名 `tokio`），`crates/yld` 仅依赖默认特性，确保 `yld` 二进制体积仍停留在 `~520 KiB`。

---

## 四、测试策略与演进

### M1.1 测试验证
1. **协议单测**（`crates/yl-proto/tests/protocol_roundtrip.rs`）：覆盖帧编解码、零长度与超限拒收、`tokio` feature 异步/同步互通（若启用）；
2. **构建门禁**：验证 `yld` 在 `aarch64-unknown-linux-musl` 与 `x86_64-unknown-linux-musl` 静态编译通过、产物为完全静态 ELF 且体积 `<1 MiB`；
3. **真机 KVM 验证**（`make lima-smoke-m1`）：
   - `console.log` 确认伪文件系统挂载无致命报错且输出 `yld 0.1.0 ready on vsock port 9000`；
   - 宿主经 `vsock` 发送 `GuestRequest::Ping`，收到 `GuestEvent::Pong { version: "0.1.0", pid: 1 }`；
   - 连续发送多次 `Ping`（并发/串行多连接）均稳定返回，确认 PID 1 accept 循环无 fd 泄漏或退出。

### 向 M1.2 / M2 的演进接口
- **M1.2**：在 `crates/yld` 新增 `exec.rs`（`ExecStart` 独立 `cgroup2` 子目录 + `setsid`/`setpgid` + 管道非阻塞转发 `OutputChunk` + `ExecSignal` 进程组/cgroup 精准强杀）、`pty.rs`、`fs.rs`；
- **M2**：实现 `Quiesce`（`sync()` + 清理悬挂外部连接）与 `PostRestore`（`/dev/ptp0` 校时 + PRNG 熵注入）。
