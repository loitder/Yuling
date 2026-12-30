# Yuling M1.1 设计文档总览：首个真实 MicroVM 启动闭环

> **阶段定位**：Milestone M1 的第 1 个可独立验收子阶段（**M1.1**）  
> **上游架构**：[总体架构设计与工程路线图（v2.0）](../architecture.md) · [跨语言 API 契约治理（ADR-002）](../api-design.md)  
> **核心目标**：在 Lima ARM64 嵌套 KVM + XFS（`reflink=1`）真机底座上，跑通 **「XFS `FICLONE` 零拷贝派生 → Firecracker MicroVM 启动 → 宿主经 `virtio-vsock` 与 Guest PID 1 `yld` 完成 `Ping -> Pong` → 优雅销毁无残留」** 的最小物理闭环。

---

## 一、设计文档索引（按组件拆分）

本目录按职责边界拆分为独立组件设计文档，各组件既界定 **M1.1 落地范围**，又明确向 **M1.2–M5 的演进接口**：

| 文档 | 覆盖组件 / 路径 | 核心职责 |
| :--- | :--- | :--- |
| [yl-cow.md](yl-cow.md) | `crates/yl-cow` | 宿主机 XFS `ioctl(FICLONE)` 零拷贝磁盘派生、同卷强校验与显式回收（M2 演进至 `FOLLOW` + `UFFD` + 快照树） |
| [yl-vmm.md](yl-vmm.md) | `crates/yl-vmm` & `yl-shim` `Sandbox` | 全链路生命周期语义（containerd Task ↔ `VmState`）、sealed `Hypervisor` / `Vm` Trait 与 `FirecrackerDriver`、单一回收任务与取消安全、零 `hyper` 依赖的 UDS HTTP/1.1 与 hybrid `vsock` 握手（M5 沿同一 Trait 新增 `rust-vmm` 后端） |
| [yld.md](yld.md) | `crates/yld` & `crates/yl-proto` | Guest PID 1 引导与伪文件系统挂载、`AF_VSOCK :9000` 帧循环与孤儿回收（M1.2 演进至流式 `Exec` / `cgroup2` / PTY / 文件） |
| [m1-runtime-assets.md](m1-runtime-assets.md) | `hack/lima/` & `crates/yl-shim` | Firecracker / ARM64 Kernel / 免 root `mkfs.ext4 -d` 模板构建、`yl-shim vm-smoke` 诊断入口与 `make lima-smoke-m1` 验收 |

---

## 二、M1.1 范围边界

### 必须落地（In Scope）
1. **运行时制品与模板构建**：幂等拉取固定版本 ARM64 `firecracker` + 官方预编 `vmlinux-6.1` 内核，并用 `mkfs.ext4 -d` 构造内置 `yld`（`/sbin/init`）的最小只读模板 `rootfs.ext4`。
2. **CoW 磁盘派生（`crates/yl-cow`）**：基于 `/var/lib/yuling`（XFS `reflink=1`）实现原子 `ioctl(FICLONE)` 克隆，不支持时明确报错、绝不静默降级为拷贝。
3. **VMM 抽象与驱动（`crates/yl-vmm`）**：定义 `Hypervisor` / `Vm` Trait 与 `Created → Running ⇄ Paused → Exited` 状态机，落地 `FirecrackerDriver`（零 `hyper`/`reqwest`/`tonic`/`h2` 依赖）；`yl-shim` 的 `Sandbox` 聚合 `yl-cow` 与 `yl-vmm`，按 containerd Task 语义编排。
4. **Guest PID 1 最小引导（`crates/yld`）**：启动时幂等挂载 `/proc`、`/sys`、`/dev`、`/run`，在串口控制台输出启动日志，并通过 `AF_VSOCK :9000` 响应 `Ping -> Pong { version, pid: 1 }`。
5. **端到端真机验证**：`crates/yl-shim` 的 `vm-smoke` 子命令让一个 `Sandbox` 走完 `create → start → pause → resume → kill → wait → delete`，通过 `make lima-smoke-m1` 验证全链路与退出零残留；保持 `make check`、`make build-all` 和现有 M0.5 `make lima-smoke` 全绿。

### 明确延后（Out of Scope，留待 M1.2–M1.4）
- **流式 `Exec` / PTY / 文件读写 / 单命令 `cgroup2` 超时强杀** → M1.2；
- **`containerd-shim-v2` `Task` RPC 全量接线与每沙箱 `ext.sock`** → M1.2；
- **Jailer `chroot` / `seccomp` / `uid/gid` 降权封装** → M1.2 / M1.3；
- **`crates/yl-net` 三段端口物理隔离与 `netns` 1:1 NAT** → M1.3；
- **`sandbox.proto`、`ylet`、`yl-master` 调度与 `ylctl sandbox`** → M1.4。

---

## 三、组件协作与端到端时序

### 3.1 分层组件关系

```mermaid
flowchart TB
    SHIM["containerd-shim-yuling-v2 (crates/yl-shim)\nSandbox + guest | M1.1: vm-smoke 验收入口 | M1.2: shim-v2 Task + ShimExtService"]
    COW["crates/yl-cow\nXFS ioctl(FICLONE) 原子磁盘派生"]
    VMM["crates/yl-vmm\nHypervisor / Vm Trait + FirecrackerDriver\nLifecycle 状态机 + 回收任务"]
    PROTO["crates/yl-proto\n4B-BE 有界 JSON 帧协议 (GuestRequest / GuestEvent)"]
    FC["Firecracker 进程 (/var/lib/yuling/bin/firecracker)\nAPI UDS + vsock UDS + KVM"]
    YLD["Guest MicroVM: yld (PID 1, /sbin/init)\n挂载 /proc /sys /dev /run + AF_VSOCK :9000"]

    SHIM --> COW
    SHIM --> VMM
    SHIM --> PROTO
    VMM -->|"UDS HTTP/1.1 + kill_on_drop"| FC
    VMM <-->|"UDS CONNECT 9000"| FC
    FC -.->|"virtio-blk (cloned rootfs.ext4)"| YLD
    FC <==>|"virtio-vsock"| YLD
    PROTO -.->|"共享帧编解码"| YLD
```

### 3.2 生命周期时序（`vm-smoke` 与 M1.2 Task RPC 共用 `Sandbox`）

```mermaid
sequenceDiagram
    participant Caller as yl-shim (vm-smoke / TaskService)
    participant Sb as yl-shim Sandbox
    participant Cow as yl-cow
    participant Vmm as yl-vmm (FirecrackerDriver / FirecrackerVm)
    participant FC as Firecracker (KVM)
    participant Yld as Guest yld (PID 1)

    Caller->>Sb: timeout(Sandbox::create)
    Sb->>Cow: prepare_sandbox_rootfs (FICLONE)
    Sb->>Vmm: Hypervisor::create(&VmSpec)
    Vmm->>FC: spawn (reaper task owns Child)
    Vmm->>FC: PUT /machine-config, /boot-source, /drives/rootfs, /vsock
    Vmm-->>Sb: Vm (Created)

    Caller->>Sb: timeout(start)
    Sb->>Vmm: Vm::start
    Vmm->>FC: PUT /actions (InstanceStart)
    loop until Pong while Running
        Sb->>Vmm: connect(9000)
        Vmm->>FC: UDS "CONNECT 9000"
        Sb->>Yld: GuestRequest::Ping
        Yld-->>Sb: GuestEvent::Pong { version, pid: 1 }
    end

    Caller->>Sb: pause / resume
    Sb->>Vmm: Vm::pause / Vm::resume
    Vmm->>FC: PATCH /vm (Paused / Resumed)

    Caller->>Sb: kill, wait, delete
    Sb->>Vmm: Vm::kill
    Vmm->>FC: SIGKILL (reaper), remove sockets
    Vmm-->>Sb: VmExit { signal: 9 }
    Sb->>Cow: ClonedDisk::remove, remove dirs
```

---

## 四、宿主机目录布局契约（`/var/lib/yuling`）

所有路径均锚定在宿主机 XFS（`reflink=1`）挂载点 `/var/lib/yuling`（目录已由 [yuling-dev.yaml](../../hack/lima/yuling-dev.yaml) 预建为 `sandbox:kvm 2775`）：

```text
/var/lib/yuling/                        # XFS (reflink=1, crc=1) 根卷
├── bin/
│   └── firecracker                     # 固定版本 Firecracker 静态二进制 (0755)
├── kernels/
│   └── vmlinux-arm64                   # 官方预编 ARM64 Linux 6.1 内核 (0444)
├── templates/
│   └── base-m1/
│       └── rootfs.ext4                 # 免 root mkfs.ext4 -d 只读基线镜像 (0444)
├── sandboxes/
│   └── <sandbox_id>/                   # 32 位小写十六进制 SandboxId
│       └── rootfs.ext4                 # FICLONE 派生出的可写实例根盘 (0660)
└── run/
    └── sandboxes/
        └── <sandbox_id>/               # 每沙箱运行态目录（销毁时整体清理）
            ├── firecracker.sock        # Firecracker 控制面 API UDS (0600)
            ├── vsock.sock              # Firecracker virtio-vsock 宿主 UDS (0600)
            └── console.log             # Guest 串口输出 + Firecracker stderr（排障核心依据）
```

> [!NOTE]
> 模板 `templates/base-m1/rootfs.ext4` 与实例 `sandboxes/<id>/rootfs.ext4` 必须同处 `/var/lib/yuling` 同一 XFS 挂载点下，否则内核会以 `EXDEV` 拒绝 `FICLONE`。

---

## 五、架构红线与质量门禁

1. **依赖红线**：`Cargo.lock` 中 `yl-cow`、`yl-vmm`、`yl-shim`、`yld` 均严禁引入 `tonic`、`hyper`、`h2`、`reqwest`。
2. **Rust 工程规范**：全部新 crate 遵循 workspace lint（`unsafe_op_in_unsafe_fn = "forbid"`、`undocumented_unsafe_blocks = "warn"`），每处 `unsafe` 必须附 `// SAFETY:` 注释，公开接口无 `bool` 参数，错误类型实现 `std::error::Error + Send + Sync + 'static`。
3. **三目标零警告**：`make check` 必须在 macOS、`aarch64-unknown-linux-musl`、`x86_64-unknown-linux-musl` 三个目标上通过 `clippy -- -D warnings`。
4. **验收指标**：
   - `make check` 绿灯；
   - `make build-all` 产出双架构全部 5 个静态二进制；
   - `make lima-smoke`（M0.5 全链路）回归通过；
   - `make lima-smoke-m1` 在嵌套 KVM 上跑通：打印 `create_ms`（`FICLONE` + VMM 拉起与配置）、`ready_ms`（`start` 至 `Pong`，为 M1.4 调优 `<250ms` 建基线）、`pause_resume_ms`，验证 `pid == 1`、`exit_signal == 9` 与清理后零进程/零文件残留。
