# Yuling（御灵）总体架构设计与工程路线图

> **定位**：面向 AI Agent（Coding Agent、Computer-Use Agent 与大规模 Agentic RL Rollout）的高性能硬件级隔离 MicroVM 沙箱基础设施。  
> **核心策略**：核心架构深度对齐 **CubeSandbox（`TencentCloud/CubeSandbox`）** 与 **Kata Containers 3.x** 工业标准（`Master -> Node Agent -> containerd -> Rust Shim -> MicroVM`），同时坚持**纯 Go + Rust 双栈**、**Protobuf 单一契约真源**与**带外 `virtio-vsock` 客体通信**，摒弃非核心历史包袱，形成清晰、可分阶段复刻的演进路线。  
> **关联文档**：[跨语言 API 契约治理与协议分层设计（ADR-002）](api-design.md) · [Agent Sandbox 深度技术调研报告（2025–2026）](agent-sandbox-research.md)

---

## 一、对标 CubeSandbox 的核心架构对齐与取舍

Yuling 的目标是**一步一步复刻并演进出 CubeSandbox 级别的完整生产架构**，但在工程落地中明确区分“必须对齐的架构精髓”与“主动优化的最佳实践”：

| 架构层次 | CubeSandbox 方案 | Yuling 目标架构 | 决策定性（对齐 vs 优化） |
| :--- | :--- | :--- | :--- |
| **北向 API 网关** | `CubeAPI`（Rust Axum）+ `openapi.yml` | Go **`internal/apiserver`**（默认内置于 `yl-master`，随时可拆独立 `cmd/yl-api`） | **逻辑 1:1 拆分、部署先合后分**：隔离外部协议适配（E2B REST / MCP / Auth Callback）与调度内核，前期零多余 RPC 跳数，多集群时 50 行胶水即可独立部署 |
| **集群编排控制面** | `CubeMaster`（Go + Redis 无状态） | Go **`internal/master`**（`yl-master`）+ Redis | **100% 对齐**：纯集群编排内核（节点心跳注册、亲和调度插件、WarmPool、Redis Store），完全不感知外部 HTTP/E2B 协议 |
| **数据面入口代理** | `CubeProxy`（OpenResty / Lua） | 独立 Go 组件 **`yl-proxy`** | **架构对齐、栈优化**：控制面与高频数据面解耦，基于 Go `h2c` 统一承载 HTTP/WS/**gRPC Ingress**、E2B `envd` 桥接（含 per-sandbox Access Token）与 Wake-on-Access，**不引入 Lua/Nginx** |
| **零信任出向网关** | `CubeEgress`（OpenResty L7 MITM） | 独立 Go 组件 **`yl-egress`** | **架构对齐、栈优化**：透明 DNS 防隧道 + 域名白名单 + TLS MITM 零密钥凭证代注，纯 Go 单静态二进制交付 |
| **节点编排代理** | `Cubelet`（Go） | Go **`ylet`** | **100% 对齐**：原生使用 `containerd` Go SDK、CNI/卷插件与 `ttrpc` 扩展客户端，负责节点心跳租约、水位上报与本地编排 |
| **容器运行时标准层** | `containerd` + `CubeShim`（Rust `shim-v2`） | **`containerd`** + Rust **`yl-shim`**（`containerd-shim-yuling-v2`） | **100% 对齐行业标准**：复用 OCI 镜像/缓存/GC 生态、实现每沙箱故障域隔离与热升级，扩展通道统一走 **`ttrpc`** 保持 `<3 MiB` RSS |
| **虚拟化引擎 VMM** | `CubeHypervisor`（自研 `rust-vmm` + KVM） | Rust **`crates/yl-vmm`**（`Hypervisor` Trait） | **两步走平滑复刻**：M1–M4 先用 `FirecrackerDriver` 跑通全链路；M5 沿同一 Trait 复刻自研 `RustVmmDriver`（`<5 MiB` 内存开销） |
| **CoW 与时间机器** | `CubeCoW`（Rust：XFS `FICLONE` + `soft-dirty`） | Rust **`crates/yl-cow`**（可作 Snapshotter） | **核心对齐并增强**：XFS `FICLONE` 磁盘 `O(1)` 克隆 + `userfaultfd` 按需懒加载 + 增量脏页快照树（含 `FS-Only` 轻量快照）+ 五大克隆陷阱闭环 |
| **持久化卷框架** | E2B Volume + `HotplugVirtioFs` + 两级引用计数 | **`VolumePlugin` gRPC** + 两级引用计数 | **对齐扩展**：支持 S3/COS/NFS/JuiceFS 插件、Presigned URL 直读绕过控制面；M1–M4 支持块卷/FUSE，M5 自研 `yl-vmm` 支持原生 `virtio-fs` 热插拔 |
| **模板与生命周期** | Readiness Probe + Alias + Lifecycle Manager | **Template Pipeline** + **`LifecycleManager`** | **100% 对齐**：模板构建支持 Readiness 探针与版本 Alias；独立后台控制循环负责 Idle Auto-Pause、Hard TTL 回收与僵尸资源对账 |
| **调度插件与可观测性** | CEL + gRPC Scheduler Plugin + Prometheus | **Filter/Score 插件管线** + **Prometheus/OTel** | **对齐并增强**：支持内置打分/CEL/外部 gRPC 调度插件；全链路透传 OTel `traceparent` 并暴露节点与调度 Prometheus 指标 |
| **虚拟网络数据面** | `CubeVS`（eBPF 虚拟交换机） | **`crates/yl-net`** / CNI 插件 | **渐进对齐**：M1–M2 先用独立 `netns` + 同 IP 1:1 NAT（克隆 0ms 联网）；M4 升级 TC eBPF 虚拟交换机 |
| **客体守护进程** | `envd`（监听 Guest 网卡 TCP 端口） | Rust **`yl-agent`**（PID 1，`~517 KiB` musl，`virtio-vsock`） | **保留带外优势 + 上层兼容 E2B**：Guest 内零网络依赖、零 GC 脏页；由 `yl-proxy` 透明桥接 E2B `envd` 协议 |
| **跨语言契约治理** | `openapi.yml` + `pkgs/proto/` + `CubeShim/protoc/` | `api/proto/` + `buf` + Rust `protox`/`tonic` | **已超越**：单一 Protobuf 真源、零系统 `protoc` 依赖、CI 自动防漂移 |

### 四项「主动不盲抄」的架构红线

1. **严守 Go + Rust 纯双栈，不引入 OpenResty / Lua**：将 `yl-proxy` 和 `yl-egress` 统一用 Go 实现，避免维护第三套运行时与脚本栈。
2. **控制面「逻辑严格拆分、部署先合后分」，数据面独立拆进程**：按 `CubeAPI` vs `CubeMaster` 边界在代码层严格拆分为 `internal/apiserver`（协议适配、鉴权回调、限流）与 `internal/master`（调度、WarmPool、Redis Store），中间通过统一 `MasterService` 接口解耦；前期默认合入 `yl-master` 单进程免除多余 RPC 跳数，未来需要多集群路由或 DMZ 物理隔离时仅需新增薄入口 `cmd/yl-api` 切换为 gRPC 远程调用。高频数据面 `yl-proxy` 与出向安全网关 `yl-egress` 则保持独立进程。
3. **VMM 接口抽象优先，拒绝前期造轮子卡死主线**：先用成熟的 Firecracker 跑通快照、克隆、回滚、Proxy、Egress 与集群调度，待全链路闭环后再替换底层 `RustVmmDriver`。
4. **Guest 通信坚持带外 `virtio-vsock`**：即使 Agent 在沙箱内误删路由、改坏 `iptables` 或运行 `dockerd`，宿主机依然可通过 `virtio-vsock` 稳定控管与清理进程树。

---

## 二、技术栈与运行时边界决策（ADR-001 修订版）

### 2.1 黄金切分准则：以 `containerd-shim-v2` 为 Go / Rust 分界线

一句话准则：**面向集群调度、L7 代理、安全网关与 OCI/`containerd` 生态编排的组件统一用 Go；面向 KVM 虚拟化、每沙箱常驻进程、无 GC 确定性热路径与内核系统调用的组件统一用 Rust。**

| 阵营 | 归属组件 | 核心原因 |
| :--- | :--- | :--- |
| **Go 平面** | `yl-master`、`yl-proxy`、`yl-egress`、`ylet`、`ylctl` | 1. `containerd` 官方客户端（`containerd/v2/client`）、OCI Spec、CNI/CSI 插件与 K8s 生态均为 100% Go 一等公民；<br>2. L7 反向代理、`crypto/tls` MITM、MCP/HTTP 服务与 Redis 分布式编排生产力极高；<br>3. 不触碰 `setns`、`userfaultfd`、KVM `ioctl` 等与 Go M:N 调度器/GC 冲突的内核热路径。 |
| **Rust 平面** | `yl-shim`、`yl-vmm`、`yl-cow`、`yl-agent`、`yl-proto`、`yl-shim-api` | 1. **Per-Sandbox 极低常驻内存**：`yl-shim` 统一使用轻量 `ttrpc`（零 `tonic`/`hyper` 负担，RSS `<3 MiB`）、`yl-vmm`（终态 `<5 MiB`）、`yl-agent`（`~517 KiB` 静态 `musl`，常驻 `<2 MiB`），单机数百沙箱相比 Go 运行时节省数 GB 不可共享内存；<br>2. **无 GC 尾延迟抖动**：`userfaultfd` 缺页恢复前 100ms 密集触发数千次 4KB 缺页中断，无 GC STW 才能稳定压进 `<80ms`；<br>3. **OS 线程级内核操作安全**：`setns`、`chroot`、`seccomp-bpf`、`pidfd`、`ioctl(FICLONE)` 与 KVM 交互完全可控。 |

### 2.2 为什么坚持保留 `ylet -> containerd -> yl-shim`？

1. **复用工业级 OCI 镜像与存储基建**：直接获得 `containerd` 成熟的镜像拉取、多架构 Manifest、Content Store 去重、安全解包、GC 回收与标准 Proxy Snapshotter 插件边界，不必从零重造脆弱的镜像管理器。
2. **故障域隔离与零中断热升级**：`yl-shim` 按沙箱（或分组）独立驻留，与 `ylet`、`containerd` 进程解耦；重启或升级 `ylet` / `containerd` 时，运行中的 MicroVM 及其 `userfaultfd` 缺页服务完全不受影响。
3. **生态互操作与 K8s 平滑演进**：`yl-shim` 实现标准 `containerd-shim-v2`（`io.containerd.yuling.v2`），宿主机可直接用 `ctr`/`nerdctl` 排障，未来可直接作为 Kubernetes `RuntimeClass` 对接 `kubernetes-sigs/agent-sandbox`。
4. **双通道突破 `containerd` 原语限制**：标准 `TaskService` 仅覆盖 `Create/Start/Kill/Pause/Resume`，AI 沙箱专属的 `Snapshot / Fork / Rollback / HotplugVolume / ExecStream / AttachPty` 通过 `yl-shim` 暴露的伴生扩展通道 `shim-ext.sock`（`ShimExtService`）由 `ylet` 直接调用。
5. **代价治理**：针对 `containerd -> shim` 冷创建带来的 `~15–30ms` 路径开销，通过 **WarmPool 预热池 + 快照恢复** 彻底对用户隐藏；针对单沙箱 shim 内存占用，通过纯 Rust `yl-shim` 压至 `<4 MiB`。

---

## 三、总体系统架构

```mermaid
flowchart TB
    subgraph Clients["外部客户端与 AI Agent 生态"]
        SDK["E2B Python / JS / Go SDK (Drop-in 兼容)"]
        MCP["Coding / Computer-Use Agent (Streamable MCP /mcp)"]
        CLI["ylctl CLI (Go 运维与调试工具)"]
    end

    subgraph ClusterGo["Go 集群控制面与边缘代理层 (无状态水平扩展)"]
        MASTER["yl-master (对标 CubeAPI + CubeMaster)\nE2B REST / MCP / 亲和调度器 / WarmPool"]
        PROXY["yl-proxy (对标 CubeProxy)\n<port>-<id>.domain 反代 / envd 桥接 / Wake-on-Access"]
        EGRESS["yl-egress (对标 CubeEgress)\n透明 DNS 防隧道 / 域名白名单 / TLS MITM 凭证代注"]
        REDIS[("Redis / State Store\n元数据、节点租约、路由表")]
        MASTER <--> REDIS
        PROXY <--> REDIS
        EGRESS <--> REDIS
    end

    subgraph NodeGo["Go 计算节点编排层 (Linux/KVM 宿主机)"]
        YLET["ylet (对标 Cubelet)\nNode API v1 gRPC / 节点心跳 / CNI & 卷编排"]
        CTRD["containerd\nOCI 镜像管理 / Content Store / Snapshotter"]
        YLET -->|"containerd Go SDK"| CTRD
    end

    subgraph CrossLang["Go <-> Rust 跨语言标准边界"]
        SHIMV2["标准 containerd-shim-v2 (ttrpc TaskService)"]
        SHIMEXT["扩展 ShimExtService (api/proto/yuling/shim/v1, UDS)"]
    end

    subgraph NodeRust["Rust 隔离运行时与存储/网络内核层 (零 GC 热路径)"]
        SHIM["yl-shim (Per-Sandbox 进程, 对标 CubeShim)\n崩溃隔离 / 生命周期 / UFFD 线程 / vsock 桥接"]
        VMM["crates/yl-vmm (对标 CubeHypervisor)\nHypervisor Trait -> Firecracker (M1) / 自研 rust-vmm (M5)"]
        COW["crates/yl-cow (对标 CubeCoW)\nXFS FICLONE 磁盘 CoW + UFFD 懒加载 + 增量脏页快照树"]
        NET["crates/yl-net (对标 CubeVS)\nPer-VM netns 1:1 NAT (M1) -> TC eBPF 虚拟交换机 (M4)"]
        SHIM --> VMM
        SHIM --> COW
        SHIM --> NET
    end

    subgraph MicroVM["MicroVM 硬件隔离沙箱 (独立 Guest Linux Kernel)"]
        KRN["裁剪版 Linux LTS Kernel (virtio-mmio / vsock / ptp_kvm / vmgenid)"]
        AGT["yl-agent (Rust PID 1, ~517 KiB musl)\n多路并发 Exec / PTY / Files / cgroup2 / PostRestore"]
        TASK["用户任务进程 / 代码解释器 / 内部 Docker"]
        KRN --> AGT --> TASK
    end

    SDK -->|"控制面 REST"| MASTER
    MCP --> MASTER
    CLI --> MASTER
    CLI -.->|"单机直连诊断"| YLET
    SDK -->|"端口预览 / envd 流"| PROXY

    MASTER <-->|"Node API v1 (gRPC: UDS / mTLS HTTP2)"| YLET
    PROXY <-->|"Exec/PTY/端口流转发"| YLET

    CTRD <--> SHIMV2
    YLET <--> SHIMEXT
    SHIMV2 <--> SHIM
    SHIMEXT <--> SHIM

    VMM -.->|"KVM / API"| MicroVM
    COW -.->|"virtio-blk + UFFD"| MicroVM
    NET -.->|"virtio-net"| MicroVM
    NET -->|"出向流量引流"| EGRESS
    SHIM <-->|"virtio-vsock (crates/yl-proto)"| AGT
```

### 典型端到端请求流

1. **沙箱创建（`POST /sandboxes`）**：
   `SDK` → `yl-master`（校验配额，调度器选定亲和节点，写入 Redis 初始态）→ `gRPC NodeService/SandboxService` → 目标节点 `ylet` → 调 `containerd` 准备镜像与 `yl-cow` Snapshotter 派生 `FICLONE` CoW 磁盘 → 拉起 `yl-shim` → `yl-vmm` 从模板预热快照瞬时恢复 MicroVM（挂载 UFFD）→ `yl-agent` 执行 `PostRestore` 重置随机源与时钟 → 注册路由至 Redis 并返回就绪。
2. **命令执行 / 预览访问**：
   `SDK` → `yl-proxy`（查 Redis 定位节点；若处于 Paused 态则先通知 `yl-master` 热唤醒）→ 经 `ylet` → `yl-shim` (`shim-ext.sock`) → `virtio-vsock` → `yl-agent` 并发流式返回 `stdout/stderr` 或 PTY 字节流。
3. **时间机器（`Snapshot / Clone / Rollback`）**：
   `yl-master` → `ylet` → `yl-shim` (`ShimExtService`) → `yl-agent` 执行 `Quiesce` → `yl-vmm` 暂停 vCPU → `yl-cow` 执行磁盘 `ioctl(FICLONE)` 与增量内存脏页转储并更新快照树索引 → 毫秒级恢复或派生子沙箱。

---

## 四、Monorepo 目录结构与演进映射

仓库根目录同时维护 `go.mod` 与 `Cargo.toml`，双栈代码边界清晰。下表标注了**当前 M0 状态**与**目标终态**的映射关系：

| 路径 | 语言 | 阶段状态 | 职责边界 |
| :--- | :--- | :--- | :--- |
| `api/proto/yuling/master/v1/` | Protobuf | **M3/多集群预留** | `internal/apiserver` ↔ `internal/master` 契约（前期进程内 Go 接口，拆出 `cmd/yl-api` 时直切 gRPC） |
| `api/proto/yuling/node/v1/` | Protobuf | **M0 已落地** | 集群控制面 `yl-master` ↔ 节点代理 `ylet` 的 `Node API v1` 唯一真源（标准 gRPC，`buf` 生成 `api/gen/go/`） |
| `api/proto/yuling/shim/v1/` | Protobuf | **M0.5 已落地** | Go `ylet` ↔ Rust `yl-shim` 的 `ShimExtService` 唯一真源（**`ttrpc` over UDS**，Go 用 `buf` + `protoc-gen-go-ttrpc`，Rust 用 `ttrpc-codegen` 纯 Rust 编译） |
| `api/proto/yuling/plugin/v1/` | Protobuf | **M4 新增** | 外置 `SchedulerPlugin` 与 `VolumePlugin` 标准 gRPC 插件契约 |
| `api/openapi/` | OpenAPI | **M3 新增** | 北向对外 E2B 兼容 REST 契约真源（驱动外部 SDK 与文档） |
| `api/gen/go/` | Go (自动生成) | **M0 已落地** | `make proto` 自动生成的 Go Protobuf/gRPC 代码，严禁手改 |
| `pkg/app/` & `pkg/version/` | Go | **M0 已落地** | 通用 Cobra 守护进程应用骨架（`NamedFlagSets`、优雅停机）与构建版本元信息 |
| `cmd/yl-master/` | Go | **M0 已落地** | 控制面主入口（默认进程内装配 `internal/apiserver` + `internal/master`；多集群阶段可另起薄入口 `cmd/yl-api`） |
| `internal/apiserver/` | Go | **M0.5 已落地** | 对标 `CubeAPI`：纯北向协议适配（E2B REST / MCP / Auth Callback / 参数校验），仅依赖 `MasterService` 接口 |
| `internal/master/` | Go | **M0.5 已落地** | 对标 `CubeMaster`：纯集群编排内核（节点注册心跳、调度插件、WarmPool、Redis Store、调用 `ylet`） |
| `cmd/yl-proxy/` & `internal/proxy/` | Go | **M3 新增** | 独立 L7 数据面反代（`<port>-<id>.domain`、E2B `envd` 桥接、Wake-on-Access） |
| `cmd/yl-egress/` & `internal/egress/` | Go | **M4 新增** | 独立零信任出向安全网关（透明 DNS、域名白名单、TLS MITM 凭证代注） |
| `cmd/ylet/` & `internal/ylet/` | Go | **M0.5 已落地** | 节点编排代理（对标 `Cubelet`）：对接 `containerd` Go SDK、CNI/卷插件与 `shimclient` `ttrpc` 客户端 |
| `cmd/ylctl/` & `internal/ylctl/cmd/` | Go | **M0 已落地** | 开发者与运维 CLI 子命令树 |
| `internal/nodeclient/` & `internal/shimclient/` | Go | **M0.5 已落地** | 面向 `ylet` 的 gRPC 客户端（UDS / TCP）与面向 `yl-shim` 的 `ttrpc` UDS 客户端 |
| `crates/yl-shim-api/` | Rust | **M0.5 已落地** | 基于纯 Rust `ttrpc-codegen` 编译 `api/proto/yuling/shim/v1/` 的轻量 `ttrpc` 契约 crate（零 `protoc` / 零 `tonic`） |
| `crates/yl-shim/` | Rust | **M0.5 已落地** | `containerd-shim-yuling-v2` 进程（对标 `CubeShim`）：实现标准 `shim-v2` + `ttrpc` `ShimExtService` + 宿主机硬件探针 |
| `crates/yl-vmm/` | Rust | **M1 新增** | `Hypervisor` Trait 抽象层（M1 `FirecrackerDriver` → M5 自研 `RustVmmDriver`） |
| `crates/yl-cow/` | Rust | **M1/M2 新增** | XFS `FICLONE` CoW 磁盘引擎 + `userfaultfd` 缺页服务 + 增量脏页快照树（对标 `CubeCoW`） |
| `crates/yl-net/` | Rust | **M1/M4 新增** | Per-VM 独立 `netns` + 1:1 NAT → TC eBPF 虚拟交换机（对标 `CubeVS`） |
| `crates/yl-proto/` | Rust | **M0 已落地** | `yl-shim` ↔ `yl-agent` 共享的 `virtio-vsock` 4B-BE 有界帧协议与强类型 `SandboxId` |
| `crates/yl-agent/` | Rust | **M0 已落地** | Guest MicroVM PID 1（`~517 KiB` 静态 `musl`）：并发流式 `Exec`、PTY、文件与 `PostRestore` |
| `hack/lima/` | YAML / Shell | **M0 已落地** | macOS 本地嵌套 KVM + 40GiB XFS (`reflink=1`) + `containerd`（M0.5 加装）一体化真机测试底座 |

---

## 五、全链路协议交互、控制面治理与关键内核设计

### 5.1 六条通信链路总览（详见 [ADR-002](api-design.md)）

| 交互链路 | 通信双方 | 协议与 IDL | 核心工程约束 |
| :--- | :--- | :--- | :--- |
| **1. 北向控制面** | SDK / Agent → `yl-master` (`apiserver`) | HTTP/REST（`api/openapi/e2b-v1.yaml`）+ Streamable MCP | Auth Callback / API Key 鉴权、租户配额、北向 View DTO 与内部 Wire 解耦 |
| **2. 北向数据面** | SDK / 浏览器 → `yl-proxy` | HTTP/1.1 + WebSocket + HTTP/2（`h2c` gRPC Ingress） | `<port>-<id>.domain` 路由、E2B `envd`（`49983` 端口）透明桥接、per-sandbox Access Token 校验、Wake-on-Access 与活跃心跳 |
| **3. 集群节点层** | `yl-master` (Go) ↔ `ylet` (Go) | **标准 gRPC**（`api/proto/yuling/node/v1/`） | 单机 UDS / 集群 mTLS HTTP/2、节点租约注册心跳、变更类 RPC 幂等 `request_id`、OTel `traceparent` 透传 |
| **4. 外置插件层** | `yl-master` / `ylet` ↔ 外部插件 | **标准 gRPC**（`api/proto/yuling/plugin/v1/`） | `SchedulerPlugin`（Filter/Score）与 `VolumePlugin`（Mount/Unmount/Presign） |
| **5. 节点运行时层** | `containerd` / `ylet` (Go) ↔ `yl-shim` (Rust) | **标准 `shim-v2` + `ShimExtService`（统一 `ttrpc` over UDS）** | 唯一 Go↔Rust 跨语言契约（`shim_ext.proto`）；`yl-shim` 零 `tonic`/`hyper` 负担（RSS `<3 MiB`）；高频流直连桥接避免二次 Protobuf 封包 |
| **6. 客体带外层** | `yl-shim` (Rust) ↔ `yl-agent` (Rust) | **`virtio-vsock` 4B-BE 有界帧**（`crates/yl-proto`） | 每并发操作独立 `vsock` 流（`CONNECT 9000\n`），不依赖 Guest `eth0` |

### 5.2 生产级控制面治理与可观测性基线

- **模板与生命周期治理**：
  - 模板构建支持 **Readiness Probe**（确认 Guest 内服务就绪后再冻结快照）、**Template Alias**（无感版本切换）以及 **Memory+Disk** / **FS-Only** 双模式快照；
  - `internal/master` 内置 **`LifecycleManager`（Reconciler）**，联动 `yl-proxy` 活跃时间戳统一执行 Idle Auto-Pause、Hard TTL 销毁、失联节点僵尸沙箱与孤儿卷引用计数清理。
- **卷框架与安全鉴权**：
  - 外部持久化卷（S3/COS/NFS/JuiceFS）采用 `master` + `ylet` **两级引用计数**，大文件支持对象存储 Presigned URL 直读；
  - `internal/apiserver` 支持 `--auth-callback-url` 外部回调鉴权（透传凭证与 `X-Request-Path`/`Method`）及单机 `YULING_API_KEY` 模式；每沙箱签发独立 Access Token 供 `yl-proxy` 验签防跨沙箱越权。
- **全链路可观测性**：
  - `yl-master`、`yl-proxy` 与 `ylet` 统一暴露 Prometheus 指标（冷启动/UFFD 缺页/快照耗时直方图、调度耗时、WarmPool 命中率、沙箱 CPU/内存水位）；
  - 通过 HTTP/gRPC/`ttrpc` Metadata 全链路透传 OpenTelemetry `traceparent`。

### 5.2 存储、网络与 Snapshot/Fork 五大克隆陷阱闭环

- **存储（`yl-cow` + `containerd` Snapshotter）**：OCI 镜像层由 `containerd` 管理并生成只读基础 `ext4` 模板，实例启动与分支快照通过 XFS `ioctl(FICLONE)` 在 `<1ms` 零拷贝派生。
- **克隆态网络（`yl-net`）**：所有沙箱 Guest 内部使用一致网段（如 `172.16.0.2/30`），宿主机通过每实例独立 `netns` + 1:1 NAT（M4 升级 TC eBPF）消除百实例克隆 IP 冲突，实现 0ms 联网。
- **五大克隆状态重置**：
  1. `vmgenid` 驱动内核 CSPRNG 立即重播；
  2. `yl-agent` 收到 `PostRestore` 后向预热用户态解释器（Python/NumPy 等）注入重播种钩子；
  3. `ptp_kvm`（`/dev/ptp0`）纳秒级瞬时校时，杜绝 TLS 证书时间错乱；
  4. `netns` 1:1 NAT 消除 IP/MAC 冲突；
  5. 快照前 `Quiesce` 刷盘并清理悬挂外部 TCP 连接。

---

## 六、分阶段复刻与交付路线图（M0 → M5）

### M0：工程底座与 Protobuf/gRPC 契约基线（已完成）
- 完成 Go + Rust Monorepo 骨架、`api/proto/` + `buf` + `protox`/`tonic` 零 `protoc` 契约工具链、宿主机五大内核探针、`yl-agent`（`517 KiB` musl）及双架构（ARM64/AMD64）静态交叉编译与 Lima 嵌套 KVM 验证。

### M0.5：架构边界对齐（已完成）
- **目标**：将代码骨架一次性对齐到最终的 `Go ylet → containerd → Rust yl-shim` 边界，避免在旧边界上堆砌 M1 业务代码。
- **交付物**：
  - 将 `ylet` 迁移至 Go（`cmd/ylet` + `internal/ylet`），保留 `Node API v1` gRPC 契约并原生接入 `containerd/v2/client` Go SDK；
  - 将原 `internal/controlplane` 按 `CubeAPI` / `CubeMaster` 边界拆分为 `internal/apiserver` 与 `internal/master`（通过 `MasterService` 接口解耦，仍由 `cmd/yl-master` 一体化装配启动）；
  - 新增 `api/proto/yuling/shim/v1/shim_ext.proto`（`ttrpc` over UDS）、Go `internal/shimclient` 与纯 Rust `crates/yl-shim-api`（`ttrpc-codegen`），并将原 `crates/ylet` 演进为 `crates/yl-shim`（产出 `containerd-shim-yuling-v2`：`containerd-shim` v2 骨架 + `doctor` 宿主机硬件探针 + `ttrpc` `ShimExtService`，彻底移除 `tonic`/`hyper`/`h2`）；
  - 在 `hack/lima/yuling-dev.yaml` 中预装并配置系统 `containerd`，跑通 Go `yl-master` → Go `ylet` → `containerd` / Rust `yl-shim` (`ttrpc`) 全链路真机冒烟检查。

### M1：单机沙箱全生命周期闭环（对齐基础 `Cubelet + CubeShim + VMM + envd`）
- **交付物**：
  - `crates/yl-vmm`：定义 `Hypervisor` Trait 并落地 `FirecrackerDriver`（API Socket / Jailer / cgroup2 / `pidfd`）；
  - `crates/yl-cow`：实现 XFS `FICLONE` 零拷贝 rootfs 派生与 `containerd` 镜像模板对接（含基础 Readiness Probe）；
  - `crates/yl-net`：实现每实例独立 `netns` + TAP + 1:1 NAT 出网；
  - `crates/yl-shim` & `crates/yl-agent`：打通 `containerd-shim-v2` 启动流程、`ttrpc` `ShimExtService`、流式 `Exec`（子进程组/cgroup 精准超时强杀）、PTY 与文件读写；
  - `yl-master` / `ylctl`：打通单机沙箱创建（含幂等 `request_id`）、命令执行、列表、销毁与基础 Prometheus/OTel 埋点闭环。
- **验收 SLO**：单机稳定并发 `50+` 联网 MicroVM，冷启动 `<250ms`，单命令超时不毁沙箱；重启 `ylet` 不中断运行中沙箱。

### M2：时间机器引擎与生命周期治理（对齐 `CubeCoW` + `LifecycleManager`）
- **交付物**：`crates/yl-cow` 实现模板预热快照（支持 Readiness 冻结、Template Alias、`Memory+Disk` 与 `FS-Only` 双模式快照）、`userfaultfd` 缺页服务线程（热页预取 + `MAP_PRIVATE` 页共享）、增量内存脏页追踪与树状快照链（`Pause / Resume / Snapshot / Fork / Rollback`），完成五大克隆陷阱端到端验证；`internal/master` 落地 `LifecycleManager`（Idle Auto-Pause / Hard TTL / 僵尸资源对账）。
- **验收 SLO**：快照恢复与树状 Fork **`P99 < 80ms`**，连续多代 Fork 无随机序列碰撞、无时钟漂移、0ms 联网。

### M3：数据面代理、鉴权与 E2B 完全体兼容（对齐 `CubeProxy` + `CubeAPI` OpenAPI）
- **交付物**：
  - 独立 Go `yl-proxy`（`<port>-<sandbox-id>.domain` HTTP/WS/`h2c` gRPC Ingress 转发、E2B `envd` `49983` 端口透明桥接至 `vsock`、per-sandbox Access Token 校验、空闲自动 Pause 与请求自动 Wake-on-Access 唤醒）；
  - `internal/apiserver` 落地 `--auth-callback-url` 回调鉴权 / `YULING_API_KEY` 与租户并发配额；沉淀 `api/openapi/e2b-v1.yaml` 与原生 `/mcp` 工具集。
- **验收 SLO**：官方 **E2B Python / JS SDK 仅切换 `E2B_API_URL`** 即可零修改跑通全套核心流程。

### M4：多机集群、插件生态、零信任出向与 eBPF 网络（对齐 `CubeMaster (Redis)` + `Volume/Scheduler Plugins` + `CubeEgress` + `CubeVS`）
- **交付物**：
  - `yl-master` 状态外置 Redis，实现无状态多副本、节点自注册租约心跳、插件化调度器（内置打分 + CEL + 外部 `SchedulerPlugin` gRPC）、`WarmPool` 水位编排与 Prometheus 调度指标；
  - 落地 `VolumePlugin` gRPC 框架（S3/COS/NFS/JuiceFS + 两级引用计数 + Presigned URL 直读）；
  - 独立 Go `yl-egress`（三层 DNS 防隧道 + 动态白名单 + TLS MITM 零密钥凭证代注）；
  - `crates/yl-net` 升级 TC eBPF 虚拟交换机替代传统 `iptables`/Bridge。

### M5：自研极简 VMM 终极复刻（对齐 `CubeHypervisor`）
- **交付物**：在 `crates/yl-vmm` 内基于 `rust-vmm` crates（`kvm-ioctls`、`vm-memory`、`virtio-devices` 等）实现 `RustVmmDriver`、`KVM Dirty Ring` 脏页追踪引擎与原生 `virtio-fs` 卷热插拔（`HotplugVirtioFs`）；上层 `yl-shim` / `ylet` / `yl-master` 零修改即可在 Firecracker 与自研 VMM 间配置切换。
- **验收 SLO**：单实例 VMM 内存开销 **`<5 MiB`**，快照恢复 **`<60ms`**。
