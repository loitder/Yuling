# Yuling（御灵）总体架构设计与工程路线图（v2.0）

> **定位**：面向 AI Agent（Coding Agent、Computer-Use Agent 与大规模 Agentic RL Rollout）的高性能硬件级隔离 MicroVM 沙箱基础设施。  
> **核心策略**：融合 **`onexstack/onex`**（Go 生产级三层工程架构）、**`TencentCloud/CubeSandbox`**（百毫秒 MicroVM 沙箱与内核态数据面）与 **`Kubernetes` / `kubernetes-sigs/agent-sandbox`**（声明式调谐与运行时标准）的核心优势，采用 **「五平面、控制/数据物理分流、命令式快路径 + 声明式调谐器、元数据 + 协调双存储」** 的纯 **Go + Rust 双栈** 架构。  
> **关联文档**：[跨语言 API 契约治理与协议分层设计（ADR-002）](api-design.md) · [CubeSandbox 架构深度剖析](cubesandbox-architecture-research.md) · [Agent Sandbox 深度技术调研报告（2025–2026）](agent-sandbox-research.md)

---

## 一、对标主流开源项目的核心架构取舍

Yuling 的设计明确界定对 **`onexstack/onex`**、**`CubeSandbox`** 与 **`Kubernetes / agent-sandbox`** 的借鉴与取舍：

| 架构层次 | 行业标杆方案 | Yuling 2.0 目标架构 | 决策定性（对齐 vs 优化） |
| :--- | :--- | :--- | :--- |
| **北向 API 网关** | `CubeAPI`（Rust Axum）+ `openapi.yml` | Go **`internal/ylmaster/handler/http`**（默认合入 `yl-master`，随时可拆 `cmd/yl-api`） | **逻辑 1:1 拆分、部署先合后分**：隔离外部协议适配（E2B REST / OpenAPI / MCP / AuthN）与调度内核（仅依赖 `biz.IBiz`），前期零多余 RPC 跳数，多集群时新增薄入口即可物理拆出 |
| **集群编排与调谐控制面** | `CubeMaster`（命令式热路径）+ K8s `scheduler` / `controller-manager` + `onex` 三层 | Go **`internal/ylmaster/{handler,biz,scheduler,controller,store,model}`** | **混合双引擎**：创建/恢复/Fork 走同步命令式热路径（保 `<80–250ms` 延迟，带幂等 `request_id` 与调度 `Reserve` 防并发超卖）；Lease/Idle/TTL/WarmPool/快照同步走 K8s 水平触发 `controller/` Reconciler |
| **状态与路由双存储** | `CubeSandbox`（MySQL/PG + Redis + S3）；`onex`（DB + Redis） | **`MetadataStore`**（Memory/SQLite → PostgreSQL）+ **`CoordStore`**（Memory → Redis） | **双存储职责分离**：关系型存储管模板/快照 DAG/沙箱账本/配额/Job；Redis 专管路由表、节点端点、分布式锁与 Route Invalidation Stream（由 `internal/coordkey` 单包统一构造 Key） |
| **重型模板构建** | `CubeTemplateCenter`（独立 Go 服务，不直连计算节点） | 独立 Go 组件 **`yl-builder`**（M3/M4 拆出） | **特权与 I/O 隔离**：将 OCI 镜像解包、`mkfs.ext4` 与制品上传 S3 从 `yl-master` 剥离，避免特权暴露与 I/O 尖峰拖慢控制面 SLO |
| **数据面入口代理** | `CubeProxy`（OpenResty / Lua，直连 `NodeIP:hostPort`） | 独立纯 Go 组件 **`yl-proxy`**（零 Gin，原生 `net/http` + `h2c`） | **架构对齐、数据面彻底绕过 `ylet`**：业务端口预览（`<port>-<id>.domain` / Path 双模式）直连 `NodeIP:hostPort → yl-net → VM`；E2B `envd`/Agent 指令经节点轻量 `vsock` 隧道直连 `yl-agent`，**零中转经过 `ylet` 控制面** |
| **零信任出向网关** | `CubeEgress`（OpenResty L7 TPROXY MITM） | 独立纯 Go 组件 **`yl-egress`** | **架构对齐、栈优化**：透明 DNS 防隧道 + 域名白名单 + TLS MITM 零密钥凭证代注，纯 Go 单静态二进制交付 |
| **节点编排代理** | `Cubelet`（Go）/ `kubelet`（Go） | Go **`ylet`**（纯控制面，零热路径业务流量） | **100% 对齐**：原生使用 `containerd` Go SDK、按 `sandbox_id` 路由 `ttrpc` `ShimExtService`、负责 `ClusterService` 租约心跳、本地空闲流量观测与 CNI/卷编排 |
| **容器运行时标准层** | `containerd` + `CubeShim`（Rust `shim-v2` + `--print-capabilities`） | **`containerd`** + Rust **`yl-shim`**（`containerd-shim-yuling-v2`） | **标准对齐 + 能力边界厘清**：节点级预检走 `doctor` 与编译期 `--print-capabilities`（零创建热路径探测）；沙箱级扩展内嵌于每沙箱 shim 的 `ttrpc` 栈（零 `tonic`/`hyper`/`h2`，RSS `<3 MiB`），同时可直接作为 K8s `RuntimeClass` 对接 `agent-sandbox` |
| **虚拟化引擎 VMM** | `CubeHypervisor`（自研 `rust-vmm` + KVM） | Rust **`crates/yl-vmm`**（`Hypervisor` Trait） | **两步走平滑复刻**：M1–M4 先用 `FirecrackerDriver` 跑通全链路；M5 沿同一 Trait 复刻自研 `RustVmmDriver`（`<5 MiB` 内存开销） |
| **CoW 与时间机器** | `CubeCoW` + `Cubestor`（XFS `FICLONE` + `FOLLOW` 复用父卷页缓存） | Rust **`crates/yl-cow`**（可作 Snapshotter） | **核心对齐并规避冷读陷阱**：XFS `FICLONE` 磁盘 $O(1)$ 克隆 + **父卷只读基线 fd 复用（类 `FOLLOW`）/`UFFD_FEATURE_MINOR_SHMEM`** 消除新 `inode` 页缓存冷读 + 增量脏页快照树 + 同步本地提交与异步远端同步 |
| **虚拟网络数据面** | `CubeVS`（3 段 TC eBPF + 三段端口物理隔离） | **`crates/yl-net`** / CNI 插件 | **渐进对齐**：M1 起即固化三段端口物理隔离（`10k-19k` / `20k-29k` / `30k-65k`）与每实例 `netns` 1:1 NAT；M4 升级 3 段 TC eBPF 虚拟交换机与原子 DNS 学习 |
| **客体守护进程** | 双进程：`cube-agent` (`vsock`) + `envd` (TCP `:49983`) | Rust **`yl-agent`**（PID 1，`~520 KiB` musl，`virtio-vsock` 多路流式帧） | **单进程带外优先 + 可选逃生舱**：Guest 零网络依赖、零 GC 脏页、单 Exec 独立 cgroup2 隔离；由 `yl-proxy` / 节点 `vsock` 隧道透明桥接 E2B `envd`，同时保留模板内启用原生 `envd` 的兼容能力 |
| **跨语言契约治理** | `openapi.yml` + `pkgs/proto/` + `CubeShim/protoc/` | `api/proto/` + `buf v2` + Rust `ttrpc-codegen` | **单一事实来源（SSOT）**：零系统 `protoc` 依赖，Go/Rust 双栈自动生成并在 `make check` 强校验防漂移 |

### 五项架构红线

1. **严守 Go + Rust 纯双栈，不引入 OpenResty / Lua**：将 `yl-proxy` 和 `yl-egress` 统一用原生 Go（无 Gin）实现，避免维护第三套运行时与脚本栈。
2. **控制面与数据面彻底物理分流**：`ylet` 仅承载控制面 RPC 与本地运维观测，严禁把高频入站预览流量或大文件流代理压进 `ylet`。
3. **热路径同步命令式 + 后台 K8s 声明式调谐**：既守住 `<80ms` 交互创建/恢复延迟，又靠水平触发 Reconciler 保障异常崩溃后的终态自愈；对挂载共享存储的失联节点**严禁无 Fencing 自动跨机驱逐**，防止双写脑裂。
4. **节点级能力与沙箱级运行期解耦**：创建热路径不做宿主机能力探测，改由 `ylet` 启动预检 + `containerd-shim-yuling-v2 --print-capabilities` 编译期声明驱动。
5. **VMM 接口抽象优先，Guest 坚持带外 `virtio-vsock`**：先用 Firecracker 跑通闭环再演进 `rust-vmm`；即使沙箱内误删路由或运行 `dockerd`，宿主仍可通过 `virtio-vsock` 稳定控管与清理进程树。

---

## 二、技术栈与运行时边界决策（ADR-001）

### 2.1 黄金切分准则：以 `containerd-shim-v2` 为 Go / Rust 分界线

一句话准则：**面向集群编排、声明式调谐、L7 代理、安全网关与 OCI/`containerd` 生态的组件统一用 Go；面向 KVM 虚拟化、每沙箱常驻进程、无 GC 确定性热路径与内核系统调用的组件统一用 Rust。**

| 阵营 | 归属组件 | 核心原因 |
| :--- | :--- | :--- |
| **Go 平面** | `yl-master`、`yl-proxy`、`yl-egress`、`yl-builder`、`ylet`、`ylctl` | 1. `containerd` 官方客户端（`containerd/v2/client`）、OCI Spec、CNI/CSI 与 K8s 生态均为 Go 一等公民；<br>2. L7 反向代理、`crypto/tls` MITM、Streamable MCP、Redis/PG 编排与 Reconciler 工程效率极高；<br>3. 不触碰 `setns`、`userfaultfd`、KVM `ioctl` 等与 Go M:N 调度器/GC 冲突的内核热路径。 |
| **Rust 平面** | `yl-shim`、`yl-vmm`、`yl-cow`、`yl-net`、`yl-agent`、`yl-proto`、`yl-shim-api` | 1. **Per-Sandbox 极低常驻内存**：`yl-shim` 统一使用轻量 `ttrpc`（零 `tonic`/`hyper`/`h2`，RSS `<3 MiB`）、`yl-vmm`（终态 `<5 MiB`）、`yl-agent`（`~520 KiB` 静态 `musl`，常驻 `<2 MiB`）；<br>2. **无 GC 尾延迟抖动**：`userfaultfd` 缺页恢复前 100ms 密集触发数千次 4KB 缺页中断，无 GC STW 才能稳定压进 `<80ms`；<br>3. **OS 线程级内核操作安全**：`setns`、`chroot`、`seccomp-bpf`、`pidfd`、`ioctl(FICLONE)` 与 KVM 交互完全可控。 |

### 2.2 为什么坚持保留 `ylet -> containerd -> yl-shim`？

1. **复用工业级 OCI 镜像与存储基建**：直接获得 `containerd` 的镜像拉取、多架构 Manifest、Content Store 去重、安全解包、GC 回收与标准 Proxy Snapshotter 插件边界。
2. **故障域隔离与零中断热升级**：每沙箱独立 `yl-shim` 与 `ylet`、`containerd` 进程解耦；重启或升级 `ylet` / `containerd` 时，运行中的 MicroVM 及其 UFFD 服务零中断，重启后可扫描重连存量沙箱。
3. **双栖生态与 K8s 平滑演进**：`containerd-shim-yuling-v2` 遵守 `containerd-shim-v2`（`io.containerd.yuling.v2`），宿主机可直接用 `ctr`/`nerdctl` 排障，也可直接作为 K8s `RuntimeClass` 接入 `kubernetes-sigs/agent-sandbox`。
4. **单栈 `ttrpc` 突破标准容器原语限制**：AI 沙箱专属的 `Snapshot / Fork / Rollback / HotplugVolume / OpenDataStream` 通过每沙箱 `yl-shim` 暴露的 `ShimExtService`（`ttrpc` over UDS `/var/lib/yuling/run/shims/<sandbox_id>/ext.sock`）调用，不给 shim 引入第二套 RPC 栈。

---

## 三、总体五平面系统架构

```mermaid
flowchart TB
    subgraph Clients["接入生态 (Clients & AI Agents)"]
        SDK["E2B Python / JS / Go SDK (Drop-in)"]
        MCP["Coding / Computer-Use Agent (Streamable MCP)"]
        CLI["ylctl (Go 运维与诊断 CLI)"]
        K8S["可选: Kubernetes + agent-sandbox (RuntimeClass)"]
    end

    subgraph EdgePlane["平面一: 边缘数据面与安全网关 (纯 Go, 无状态水平扩展)"]
        PROXY["yl-proxy (对标 CubeProxy)\nHost/Path 路由 | Access Token 验签 | Wake-on-Access | envd 桥接"]
        EGRESS["yl-egress (对标 CubeEgress)\n透明 DNS 防隧道 | 域名白名单 | TLS MITM 凭证代注"]
    end

    subgraph ControlPlane["平面二: 集群控制与调谐平面 (Go, 逻辑拆分 / 先合后分)"]
        subgraph MASTER["yl-master (按需拆出 cmd/yl-api)"]
            API_H["handler/http (E2B REST / OpenAPI / MCP / AuthN)"]
            CLU_H["handler/grpc (ClusterService: Register / Lease)"]
            BIZ["biz/ (同步热路径) + scheduler/ (Filter/Score/Reserve)"]
            CTRL["controller/ (K8s 水平触发 Reconcilers)\nLease | Lifecycle(Idle/TTL) | WarmPool | SnapshotSync"]
            API_H --> BIZ
            CLU_H --> BIZ
            CTRL --> BIZ
        end
        BUILDER["yl-builder (独立特权隔离构建器, M3/M4)\nOCI 解包 -> ext4 制品 -> S3 上传"]
    end

    subgraph StatePlane["共享状态层 (双存储职责严格分离)"]
        META[("MetadataStore\nMemory/SQLite -> PostgreSQL\n模板/快照DAG/沙箱账本/配额/Job")]
        COORD[("CoordStore\nMemory -> Redis\n路由表/节点端点/分布式锁/Route Stream")]
        OBJ[("Artifact & Shared Storage\nS3/MinIO + 可选 JuiceFS")]
    end

    subgraph NodePlane["平面三: 计算节点编排平面 (Go, 控制面专属)"]
        YLET["ylet (对标 Cubelet / kubelet)\nNode/Sandbox/Snapshot gRPC | Lease Registrar\n本地空闲流量观测 | containerd & 卷/网络编排"]
        CTRD["containerd\nOCI 镜像管理 / Content Store / Snapshotter"]
        YLET -->|"containerd Go SDK"| CTRD
    end

    subgraph RuntimePlane["平面四: Rust 隔离与存储/网络内核平面 (零 GC 热路径)"]
        SHIM["containerd-shim-yuling-v2 (Per-Sandbox 进程)\nTaskService + ShimExtService (统一 ttrpc)\n--print-capabilities | UFFD 线程 | vsock 多路复用"]
        VMM["crates/yl-vmm (Hypervisor Trait)\nFirecrackerDriver (M1-M4) -> RustVmmDriver (M5)"]
        COW["crates/yl-cow (CoW & 时间机器)\nXFS FICLONE + FOLLOW 页缓存复用 + UFFD + 增量脏页快照"]
        NET["crates/yl-net (网络数据面)\n三段端口隔离 | netns NAT (M1) -> TC eBPF yl-vs (M4)"]
        SHIM --> VMM
        SHIM --> COW
        SHIM --> NET
    end

    subgraph GuestPlane["平面五: MicroVM 硬件隔离沙箱 (独立 Guest Linux Kernel)"]
        AGENT["yl-agent (Rust PID 1, ~520 KiB musl)\nvirtio-vsock 多路流式 Exec/PTY/Files | cgroup2 | PostRestore"]
        TASK["用户任务进程 / Web 服务 / 内部 Docker"]
        AGENT --> TASK
    end

    SDK -->|"控制面 E2B REST"| API_H
    MCP --> API_H
    CLI --> API_H
    BIZ <--> META
    BIZ <--> COORD
    BUILDER <--> META
    BUILDER --> OBJ
    BIZ <-->|"Node/Sandbox/Snapshot gRPC (mTLS)"| YLET
    YLET -->|"ClusterService Lease gRPC"| CLU_H
    K8S -.->|"RuntimeClass 直连复用"| CTRD

    SDK -->|"业务端口预览 / envd 流"| PROXY
    PROXY <-->|"查路由/端点/失效订阅"| COORD
    PROXY -.->|"AutoResume 唤醒回调"| API_H
    PROXY ==>|"直连 NodeIP:hostPort (绕过 ylet)"| NET
    PROXY ==>|"直连节点 vsock 数据隧道 (绕过 ylet)"| SHIM

    CTRD <-->|"shim-v2 ttrpc"| SHIM
    YLET <-->|"Per-Sandbox ShimExt ttrpc"| SHIM
    SHIM <-->|"virtio-vsock 流式帧 (yl-proto)"| AGENT
    VMM -.->|"KVM"| GuestPlane
    COW -.->|"virtio-blk + UFFD"| GuestPlane
    NET <==>|"TAP / virtio-net"| TASK
    NET ==>|"出向 L7 引流"| EGRESS
```

### 典型端到端请求流

1. **沙箱创建（`POST /sandboxes` — 同步快路径）**：
   `SDK` → `yl-master`（鉴权、配额、幂等 `request_id` 校验 → `scheduler` 过滤/打分并乐观 `Reserve` 资源 → 写 `MetadataStore` `Creating` 态）→ `gRPC SandboxService` → 目标节点 `ylet` → `containerd` 准备镜像与 `yl-cow` `FICLONE` CoW 磁盘 → 拉起每沙箱 `yl-shim` → `yl-vmm` 从预热快照瞬时恢复（挂载 UFFD）→ `yl-agent` 执行 `PostRestore` → `yl-net` 分配 `20000–29999` 宿主机映射端口 → `yl-master` 通过 Lua 原子脚本写入 `CoordStore` 路由与归属锁、广播 Route Stream 失效事件，置为 `Running` 返回。
2. **业务端口访问与命令执行（彻底绕过 `ylet`）**：
   - **Web / TCP 端口预览**：`SDK/浏览器` → `yl-proxy`（验签 Access Token，查 `CoordStore` 获取 `HostID → NodeIP` 与 `hostPort`；若 `Paused` 则先回调 `yl-master` 执行 Wake-on-Access）→ **直连 `NodeIP:hostPort` → `yl-net` (NAT/eBPF) → Guest 服务**；
   - **Exec / PTY / Files（带外 E2B `envd` / MCP）**：`SDK` → `yl-proxy` → 节点侧轻量 `vsock` 数据隧道直连对应沙箱 `yl-shim` → `virtio-vsock` → `yl-agent` 多路并发流式返回（若模板选择启用原生 `envd`，亦可走端口预览链路直达 `:49983`）。
3. **时间机器（`Snapshot / Fork / Rollback`）**：
   `yl-master` → `ylet` → 目标沙箱 `yl-shim` (`ShimExtService`) → `yl-agent` 执行 `Quiesce` → `yl-vmm` 暂停 vCPU → `yl-cow` 执行磁盘 `ioctl(FICLONE)` 与增量脏页落盘（本地毫秒级提交立即返回，后台异步同步至 S3/JuiceFS 并由 `SnapshotSyncController` 更新 `remote_status=ready`）。

---

## 四、Monorepo 目录结构与演进映射

仓库根目录同时维护 `go.mod` 与 `Cargo.toml`，下表标注**当前 M0.5 已落地状态**与**终态演进映射**：

| 路径 | 语言 | 阶段状态 | 职责边界 |
| :--- | :--- | :--- | :--- |
| `api/proto/yuling/master/v1/` | Protobuf | **M0.5 已落地** | `ylet` ↔ `yl-master` 的 `ClusterService` 契约（`RegisterNode`/`Heartbeat`/`DeregisterNode`；未来拆 `cmd/yl-api` 时可扩展内部 `MasterService`） |
| `api/proto/yuling/node/v1/` | Protobuf | **M0.5 已落地** | `yl-master` ↔ `ylet` 标准 gRPC 真源（已落地 `NodeService`；M1/M2 增量扩展 `SandboxService`/`SnapshotService`） |
| `api/proto/yuling/shim/v1/` | Protobuf | **M0.5 已落地** | Go `ylet` ↔ Rust `yl-shim` 的唯一跨语言契约 `ShimExtService`（**`ttrpc` over UDS**，Go 用 `buf` + `protoc-gen-go-ttrpc`，Rust 用纯 Rust `ttrpc-codegen`） |
| `api/proto/yuling/plugin/v1/` | Protobuf | **M4 新增** | 外置 `SchedulerPlugin` 与 `VolumePlugin` 标准 gRPC 插件契约 |
| `api/openapi/` | OpenAPI | **M3 新增** | 北向对外 E2B 兼容 REST 契约真源（`e2b-v1.yaml`） |
| `api/gen/go/` | Go (自动生成) | **M0.5 已落地** | `make proto` 自动生成的 Go Protobuf/gRPC/ttrpc 代码，严禁手改 |
| `pkg/{app,errorsx,grpcx,httpx,options,server,version}/` | Go | **M0.5 已落地** | 跨服务复用的 `onex` 风格基础框架（隔离 Viper、点分 Options、预绑定优雅停机、HTTP↔gRPC 错误映射、Gin/gRPC 中间件）；M1 增量补齐 `pkg/telemetry/` 与 TLS Options |
| `cmd/yl-master/` & `internal/ylmaster/` | Go | **M0.5 已落地** | 控制面入口与分层实现：`handler/{http,grpc}`、`biz/`、`store/`（`memory` → `postgres`+`redis`）、`model/`；M1/M2 增设 `scheduler/` 与 `controller/` |
| `cmd/ylet/` & `internal/ylet/` | Go | **M0.5 已落地** | 节点编排代理（对标 `Cubelet`）：`handler/grpc`、`biz/`、`runtime/`（`containerd` SDK + `yl-shim` 驱动）、`registrar/`（租约心跳）；M2 增设本地空闲观测 `observer/` |
| `cmd/ylctl/` & `internal/ylctl/cmd/` | Go | **M0.5 已落地** | 开发者与运维 CLI 子命令树（`status`/`doctor`/`version`，M1 增设沙箱子命令） |
| `cmd/yl-proxy/` & `internal/proxy/` | Go | **M3 新增** | 纯 Go L7 数据面反代（Host/Path 双路由、`h2c` gRPC Ingress、E2B `envd`/vsock 桥接、Wake-on-Access） |
| `cmd/yl-egress/` & `internal/egress/` | Go | **M4 新增** | 纯 Go 零信任出向网关（透明 DNS、域名白名单、TLS MITM 凭证代注） |
| `cmd/yl-builder/` & `internal/builder/` | Go | **M3/M4 新增** | 独立特权隔离模板构建器（OCI 解包 → `ext4` 制作 → 上传 S3，不直连计算节点） |
| `internal/coordkey/` | Go | **M3 新增** | 跨 `yl-master`/`yl-proxy`/`yl-egress` 共享的强类型 Redis 命名空间契约（`yl:v1:{scope}:{resource}:{id}`） |
| `internal/nodeclient/` & `internal/shimclient/` | Go | **M0.5 已落地** | 面向 `ylet` 的 gRPC 客户端（UDS/TCP）与面向 `yl-shim` 的 `ttrpc` UDS 客户端 |
| `crates/yl-shim-api/` | Rust | **M0.5 已落地** | 基于纯 Rust `ttrpc-codegen` 编译 `api/proto/yuling/shim/v1/` 的轻量 `ttrpc` 契约 crate |
| `crates/yl-shim/` | Rust | **M0.5 已落地** | `containerd-shim-yuling-v2`：`shim-v2` 骨架 + `ttrpc` `ShimExtService` + `doctor` 内核探针 + `--print-capabilities` 编译期能力声明 |
| `crates/yl-vmm/` | Rust | **M1 新增** | `Hypervisor` Trait 抽象层（M1 `FirecrackerDriver` → M5 自研 `RustVmmDriver`） |
| `crates/yl-cow/` | Rust | **M1/M2 新增** | XFS `FICLONE` + `FOLLOW` 页缓存复用 + `userfaultfd` 缺页服务 + 增量脏页快照树 |
| `crates/yl-net/` | Rust | **M1/M4 新增** | 三段端口隔离 + Per-VM 独立 `netns` 1:1 NAT → 3 段 TC eBPF 虚拟交换机 |
| `crates/yl-proto/` | Rust | **M0.5 已落地** | `yl-shim` ↔ `yl-agent` 共享的 `virtio-vsock` 4B-BE 有界帧协议（M1 升级多路流式 Exec/PTY/Files） |
| `crates/yl-agent/` | Rust | **M0.5 已落地** | Guest MicroVM PID 1（`~520 KiB` 静态 `musl`）：M1 接入流式并发 Exec、cgroup2 隔离、PTY、文件与 `PostRestore` |
| `hack/lima/` | YAML / Shell | **M0.5 已落地** | macOS 本地嵌套 KVM + 40GiB XFS (`reflink=1`) + `containerd` 一体化真机冒烟底座 |

---

## 五、全链路协议分层、状态治理与关键内核设计

### 5.1 七条通信链路总览（详见 [ADR-002](api-design.md)）

| 交互链路 | 通信双方 | 协议与 IDL | 核心工程约束 |
| :--- | :--- | :--- | :--- |
| **1. 北向控制面** | SDK / Agent / `ylctl` → `yl-master` (`handler/http`) | HTTP/REST（`api/openapi/e2b-v1.yaml`）+ Streamable MCP | Auth Callback / API Key 鉴权、租户配额、北向 View DTO 与内部 Wire 解耦 |
| **2. 北向数据面** | SDK / 浏览器 → `yl-proxy` | HTTP/1.1 + WebSocket + HTTP/2（`h2c`） | Host/Path 双模式路由、per-sandbox Access Token 校验、Wake-on-Access；**转发直连目标节点数据面，绕过 `ylet`** |
| **3. 节点注册租约层** | `ylet` (Go) → `yl-master` (Go) | **标准 gRPC**（`api/proto/yuling/master/v1/cluster.proto`） | `RegisterNode`/`Heartbeat`/`DeregisterNode`；M4 启用 mTLS + `NodeRestriction`（节点仅可更新自身租约） |
| **4. 集群节点编排层** | `yl-master` (Go) → `ylet` (Go) | **标准 gRPC**（`api/proto/yuling/node/v1/`） | 单机 UDS / 集群 mTLS HTTP/2、变更类 RPC 幂等 `request_id`、OTel `traceparent` 透传 |
| **5. 外置插件层** | `yl-master` / `ylet` ↔ 外部插件 | **标准 gRPC**（`api/proto/yuling/plugin/v1/`） | `SchedulerPlugin`（Filter/Score）与 `VolumePlugin`（Mount/Unmount/Presign） |
| **6. 节点运行时层** | `containerd` / `ylet` (Go) ↔ `yl-shim` (Rust) | **标准 `shim-v2` + `ShimExtService`（统一 `ttrpc` over UDS）** | 唯一 Go↔Rust 跨语言契约（`shim_ext.proto`）；`yl-shim` 零 `tonic`/`hyper`/`h2`；编译期 `--print-capabilities` 实现零热路径探测 |
| **7. 客体带外层** | `yl-shim` (Rust) ↔ `yl-agent` (Rust) | **`virtio-vsock` 4B-BE 有界帧**（`crates/yl-proto`） | 每并发操作独立 `vsock` 流（`CONNECT 9000`），不依赖 Guest `eth0` |

### 5.2 生产级控制面治理、双存储与防脑裂基线

- **核心领域状态机（`Creating / Running / Pausing / Paused / Resuming / Unknown / Deleting / Failed`）**：
  - 所有写操作携带客户端 `request_id` 与乐观并发 `ResourceVersion`，支持安全重试；
  - 暂停时从 `CoordStore`（Redis）仅摘除拨号路由字段，**保留 Access Token 供 `yl-proxy` 在 Wake-on-Access 时验签**；路由变更通过 Redis Stream 广播各副本即时失效本地缓存，并用原子 `route-owner` 锁杜绝端口复用串流；
  - **节点本地空闲观测**：空闲计时由计算节点本地观测入站流量触发，绝不让 `yl-proxy` 每次请求写 Redis；
  - **硬件宕机防脑裂**：节点租约超时后由 `LeaseController` 标为 `Down` 停止新调度并将存量沙箱置为 `Unknown`，对挂载共享存储的沙箱**禁止自动跨机驱逐**，必须经人工确认物理隔离（Fence）后显式触发重建。
- **卷框架、鉴权与可观测性**：
  - 外部持久化卷（S3/COS/NFS/JuiceFS）采用 `master` + `ylet` **两级引用计数**，大文件支持对象存储 Presigned URL 直读；
  - `yl-master/handler/http` 支持 `--auth-callback-url` 外部回调鉴权与单机 `YULING_API_KEY` 模式；
  - 统一暴露 Prometheus 指标（冷启动/UFFD 缺页/快照耗时直方图、调度耗时、WarmPool 命中率）与 W3C `traceparent` 全链路追踪。

### 5.3 存储、网络与 Snapshot/Fork 五大克隆陷阱闭环

- **存储（`yl-cow` + `containerd` Snapshotter）**：
  - OCI 镜像由 `containerd` 管理，模板冻结生成只读基础 `ext4` 与内存快照；
  - 实例启动通过 XFS `ioctl(FICLONE)` 在 `<1ms` 零拷贝派生，并通过**父卷只读基线 fd 复用（类 `FOLLOW`）或 `UFFD_FEATURE_MINOR_SHMEM`** 解决新 `inode` 导致的宿主机 Page Cache 冷读瓶颈；
  - Pause/Snapshot 采用「本地毫秒级提交立即返回 + 后台按脏块位图异步同步远端共享存储」解耦。
- **克隆态网络与端口三段物理隔离（`yl-net`）**：
  - 所有沙箱 Guest 内部使用一致网段，宿主机固化三段互不重叠的端口空间：`10000–19999`（宿主本地出站）、`20000–29999`（沙箱入站映射端口池）、`30000–65535`（沙箱出站 SNAT 源端口池），彻底避免 Hairpin 与回包冲突；
  - M1–M2 先用独立 `netns` + 1:1 NAT 实现 0ms 联网；M4 升级 3 段 TC eBPF（`from_cube` / `from_world` / `from_envoy`）及原子 DNS 学习注回。
- **五大克隆状态重置**：
  1. `vmgenid` 驱动内核 CSPRNG 立即重播；
  2. `yl-agent` 收到 `PostRestore` 后向预热用户态解释器注入重播种钩子；
  3. `ptp_kvm`（`/dev/ptp0`）纳秒级瞬时校时，杜绝 TLS 证书时间错乱；
  4. `netns` / eBPF 1:1 NAT 消除 IP/MAC 冲突；
  5. 快照前 `Quiesce` 刷盘并清理悬挂外部 TCP 连接。

---

## 六、分阶段交付路线图（M0 → M5）

### M0：工程底座与 Protobuf/gRPC 契约基线（已完成）
- 完成 Go + Rust Monorepo 骨架、`buf` 零 `protoc` 工具链、宿主机五大内核探针、`yl-agent` 静态 `musl` 二进制及双架构交叉编译与 Lima 嵌套 KVM 验证。

### M0.5：架构边界对齐与 2.0 骨架校准（已完成）
- 将 `ylet` 迁移至 Go 并原生接入 `containerd/v2/client`；
- `yl-master` 与 `ylet` 对齐 `onex` 三层架构 + `pkg/options` + `pkg/server` + 动态 `ClusterService` 节点注册心跳；
- 落地 `api/proto/yuling/shim/v1/shim_ext.proto`（`ttrpc` over UDS）、Go `internal/shimclient`、纯 Rust `crates/yl-shim-api` 与 `crates/yl-shim`（`containerd-shim-yuling-v2`，含 `--print-capabilities` 编译期能力声明，零 `tonic`/`hyper`/`h2`）；
- 跑通 Go `yl-master` → Go `ylet` → `containerd` / Rust `yl-shim` (`ttrpc`) 真机冒烟。

### M1：单机沙箱全生命周期闭环（对齐基础 `Cubelet + CubeShim + VMM + Agent`）
- `crates/yl-vmm`：定义 `Hypervisor` Trait 并落地 `FirecrackerDriver`（API Socket / Jailer / cgroup2 / `pidfd`）；
- `crates/yl-cow`：实现 XFS `FICLONE` 零拷贝 rootfs 派生与 `containerd` 镜像模板对接；
- `crates/yl-net`：落地三段端口隔离 + Per-VM `netns` + TAP + 1:1 NAT；
- `crates/yl-proto` & `crates/yl-agent`：升级多路流式 `vsock` 帧协议，支持长连接并发 `Exec`（cgroup2 精准超时强杀）、PTY 与分片文件读写；
- `crates/yl-shim`：将 `ShimExtService` 内嵌至每沙箱 `containerd-shim-yuling-v2`（确定性 `run/shims/<id>/ext.sock`），实现 `ylet` 重启无损重连；
- `internal/ylmaster`：落地 `scheduler/`（Filter/Score/Reserve）、`controller/lease.go` 与单机沙箱创建（幂等 `request_id`）/执行/销毁及 `pkg/telemetry` 基础埋点。
- **验收 SLO**：单机稳定并发 `50+` 联网 MicroVM，冷启动 `<250ms`，单命令超时不毁沙箱；重启 `ylet` 不中断运行中沙箱。

### M2：时间机器引擎与生命周期调谐器（对齐 `CubeCoW` + `LifecycleController`）
- `crates/yl-cow`：实现模板预热快照（Readiness Probe + Alias、`Memory+Disk` / `FS-Only` 双模式）、`FOLLOW` 父卷页缓存复用、`userfaultfd` 缺页服务与增量脏页快照树（`Pause / Resume / Snapshot / Fork / Rollback`），验证五大克隆陷阱闭环；
- `internal/ylmaster/controller` & `internal/ylet/observer`：落地节点本地空闲观测与 `LifecycleController`（Idle Auto-Pause / Hard TTL / 僵尸资源对账）。
- **验收 SLO**：快照恢复与树状 Fork **`P99 < 80ms`**，连续多代 Fork 无随机序列碰撞、无时钟漂移、0ms 联网。

### M3：零中转数据面代理、构建器隔离与 E2B 完全体兼容（对齐 `CubeProxy` + `CubeAPI` + `CubeTemplateCenter`）
- 独立纯 Go `yl-proxy`（Host/Path 双路由、直连 `NodeIP:hostPort` 绕过 `ylet`、节点 `vsock` 隧道桥接 E2B `envd`、per-sandbox Access Token 校验、Wake-on-Access）；
- `internal/ylmaster/handler/http`：落地 `--auth-callback-url` / `YULING_API_KEY`、租户并发配额、`api/openapi/e2b-v1.yaml` 与原生 `/mcp`；
- 引入 `internal/coordkey` 强类型 Redis 契约与独立 `cmd/yl-builder` 特权隔离构建器。
- **验收 SLO**：官方 **E2B Python / JS SDK 仅切换 `E2B_API_URL`** 即可零修改跑通全套核心流程。

### M4：多机高可用集群、插件生态、零信任出向与 eBPF 网络
- `yl-master` 落地双存储（PostgreSQL `MetadataStore` + Redis `CoordStore` 含分布式锁与 Route Stream 失效广播）、无状态多副本、mTLS + `NodeRestriction`、CEL/外部 `SchedulerPlugin` 与 `WarmPoolController`；
- 落地 `VolumePlugin` gRPC（S3/COS/NFS/JuiceFS + 两级引用计数 + Presigned URL 直读）与 `SnapshotSyncController`（异步跨机同步 + 宕机防脑裂 Fence 流程）；
- 独立纯 Go `yl-egress`（三层 DNS 防隧道 + 域名白名单 + TLS MITM 凭证代注）；
- `crates/yl-net` 升级 3 段 TC eBPF 虚拟交换机与原子 DNS 学习。

### M5：自研极简 VMM 终极复刻（对齐 `CubeHypervisor`）
- 在 `crates/yl-vmm` 内基于 `rust-vmm` crates 实现 `RustVmmDriver`、`KVM Dirty Ring` 脏页追踪与原生 `virtio-fs` 热插拔（`HotplugVirtioFs`）；上层零修改支持在 Firecracker 与自研 VMM 间配置切换。
- **验收 SLO**：单实例 VMM 内存开销 **`<5 MiB`**，快照恢复 **`<60ms`**。
