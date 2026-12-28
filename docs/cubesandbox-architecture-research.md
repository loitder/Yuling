# CubeSandbox 架构深度调研与组件协作全景解析

> **调研基准**：`TencentCloud/CubeSandbox`（开源主干 `master` 分支，v0.9.x 架构与源码文档）。  
> **调研目标**：系统拆解 CubeSandbox 的分层架构、核心组件职责边界、跨服务通信协议与共享状态契约，梳理从沙箱创建、流量路由、自动休眠唤醒、跨机分层存储到 eBPF 零信任出网的完整协作链路，并提炼对 **Yuling（御灵）** 的架构借鉴。

---

## 目录

- [一、架构定位与设计原则](#一架构定位与设计原则)
- [二、总体拓扑与核心组件矩阵](#二总体拓扑与核心组件矩阵)
  - [2.1 四层系统架构全景图](#21-四层系统架构全景图)
  - [2.2 核心组件职责与技术栈清单](#22-核心组件职责与技术栈清单)
- [三、跨组件通信协议与共享状态契约](#三跨组件通信协议与共享状态契约)
  - [3.1 控制面与数据面通信矩阵](#31-控制面与数据面通信矩阵)
  - [3.2 Redis 统一命名空间与跨服务契约](#32-redis-统一命名空间与跨服务契约)
  - [3.3 计算节点端口三段物理隔离](#33-计算节点端口三段物理隔离)
- [四、核心协作链路深度拆解](#四核心协作链路深度拆解)
  - [4.1 链路一：沙箱创建与毫秒级热恢复](#41-链路一沙箱创建与毫秒级热恢复)
  - [4.2 链路二：数据面入站请求与双模式路由](#42-链路二数据面入站请求与双模式路由)
  - [4.3 链路三：空闲超时、AutoPause 与 AutoResume 透明唤醒](#43-链路三空闲超时autopause-与-autoresume-透明唤醒)
  - [4.4 链路四：快照、克隆与 Cubestor 跨机分层存储](#44-链路四快照克隆与-cubestor-跨机分层存储)
  - [4.5 链路五：CubeVS 纯 eBPF 隔离与 CubeEgress 零信任出网](#45-链路五cubevs-纯-ebpf-隔离与-cubeegress-零信任出网)
  - [4.6 链路六：模板构建与分发（CubeTemplateCenter 解耦）](#46-链路六模板构建与分发cubetemplatecenter-解耦)
  - [4.7 链路七：节点运维、配额防漂移与高可用容灾](#47-链路七节点运维配额防漂移与高可用容灾)
- [五、Guest 侧双守护进程与 Shim 能力扩展机制](#五guest-侧双守护进程与-shim-能力扩展机制)
  - [5.1 cube-agent 与 envd / cube-envd 的职责切分](#51-cube-agent-与-envd--cube-envd-的职责切分)
  - [5.2 CubeShim 的 shimapi 扩展与编译期能力声明](#52-cubeshim-的-shimapi-扩展与编译期能力声明)
- [六、与 Yuling（御灵）架构对照与工程借鉴](#六与-yuling御灵架构对照与工程借鉴)

---

## 一、架构定位与设计原则

CubeSandbox 是腾讯云开源的面向 AI Agent 场景的硬件隔离沙箱基础设施，基于 **RustVMM + KVM** 实现独立 Linux 内核的 MicroVM 隔离，对外原生兼容 **E2B SDK** 协议。其整体演进围绕六条核心设计原则展开：

| 设计原则 | 工程落地方式 |
| :--- | :--- |
| **Agent 优先（有状态长驻）** | 不仅覆盖短平快 Tool Call，还支持沙箱内常驻开发环境、Web 服务与数据库；原生提供 `pause / resume`、`auto_resume`、`snapshot / clone / rollback` 以及类 K8s 的 `restartPolicy + livenessProbe` |
| **硬件级强隔离** | 每个沙箱运行在独立 KVM MicroVM 中，拥有独立 Guest Linux 内核；VMM 进程经过 `seccomp` 最小系统调用白名单加固 |
| **百毫秒级启动与恢复** | 预热模板快照 + RustVMM 恢复路径 + `CubeCoW`（XFS `FICLONE`）零拷贝克隆 + `Cubestor FOLLOW` 跨卷页缓存复用 |
| **控制面无状态可水平扩容** | `CubeAPI`、`CubeMaster`、`CubeTemplateCenter`、`CubeOps` 均不保存不可重建的本地状态，统一依托外部高可用 **MySQL/PG + Redis + S3** 协同 |
| **数据面纯内核态与节点自治** | 单节点网络由 **CubeVS（三段 TC eBPF）** 取代 Linux Bridge 与 iptables NAT；空闲检测、存活探针、卷读写全部留在计算节点本地完成 |
| **零信任出网与凭据不入沙箱** | 通过 eBPF 策略打标 + TPROXY 将 L7 出站流量透明导入 **CubeEgress**（OpenResty MITM），由网关动态注入 `Authorization` 等密钥头并落盘审计 |

---

## 二、总体拓扑与核心组件矩阵

### 2.1 四层系统架构全景图

```mermaid
flowchart TB
    Client["客户端 / E2B SDK / WebUI"]

    subgraph CP["控制面 Control Plane (无状态多副本)"]
        API["CubeAPI (Rust / Axum)"]
        Master["CubeMaster (Go)"]
        TC["CubeTemplateCenter (Go)"]
        Ops["CubeOps (Go)"]
    end

    subgraph INFRA["共享状态与制品存储"]
        DB["MySQL / PostgreSQL (元数据/模板/配额/Job)"]
        Redis["Redis (路由/分布式锁/失效事件流/节点IP)"]
        S3["S3 / MinIO (模板 ext4 制品/组件包)"]
        ShareFS["JuiceFS 共享层 (跨机基线卷)"]
    end

    subgraph EDGE["边缘数据面代理"]
        Proxy["CubeProxy (OpenResty / Lua)"]
    end

    subgraph NODE["计算节点 Compute Node (数据面)"]
        OpsAgent["OpsAgent (Go :8890)"]
        Cubelet["Cubelet (Go)"]
        Containerd["containerd"]
        Shim["CubeShim (Rust Shim v2)"]
        VMM["CubeHypervisor (RustVMM / KVM)"]
        Cubestor["cubestord + CubeCoW (Rust / XFS)"]
        CubeVS["CubeVS (eBPF TC 三段程序)"]
        Egress["CubeEgress (OpenResty TPROXY)"]

        subgraph VM["MicroVM (独立 Guest 内核 / 固定 IP 169.254.68.6)"]
            Agent["cube-agent (Rust ttrpc over vsock)"]
            Envd["envd / cube-envd (:49983 HTTP/Connect)"]
            App["用户进程 / PTY / 业务服务"]
        end
    end

    Client -->|"E2B 兼容 REST"| API
    Client -->|"代码执行 / 文件 / Web 服务"| Proxy
    Client -->|"集群运维与配置"| Ops

    API -->|"gRPC"| Master
    Master <-->|"HTTP 构建提交与状态回调"| TC
    Ops -->|"Push / Pull 配额 (:8890)"| OpsAgent
    OpsAgent -->|"原子写 dynamicconf"| Cubelet

    Master <--> DB
    Master <--> Redis
    TC <--> DB
    TC --> S3
    Ops <--> DB
    Ops -->|"心跳同步 node:endpoint"| Redis
    Proxy <-->|"查路由与节点 IP"| Redis
    Proxy -.->|"AutoResume 唤醒回调"| Master

    Master -->|"gRPC (RunCubeSandbox 等)"| Cubelet
    Cubelet -->|"Shim v2 / shimapi"| Containerd
    Containerd --> Shim
    Shim -->|"launch / restore / snapshot"| VMM
    Shim <-->|"ttrpc over vsock"| Agent
    Cubelet -->|"cubestorcli 卷编排"| Cubestor
    Cubestor <-->|"NVMe / NBD /dev 块设备"| VMM
    Cubestor <-->|"Read Miss 拉块 / 增量 sync"| ShareFS

    Cubelet -->|"Go 控制面写 BPF Map"| CubeVS
    Proxy -->|"节点映射端口 (20000-29999)"| CubeVS
    CubeVS -->|"专属 TAP 网卡"| VM
    VM -->|"出站 L7 流量 (skb mark + TPROXY)"| Egress
    Egress -->|"透明回包 via cube-dev"| CubeVS
```

### 2.2 核心组件职责与技术栈清单

| 层次 | 组件名 | 语言 / 核心依赖 | 进程形态与端口 | 核心职责 |
| :--- | :--- | :--- | :--- | :--- |
| **控制面** | **CubeAPI** | Rust (Axum) | 无状态多副本 | 对外暴露 E2B 兼容 REST API；执行可插拔鉴权回调；将外部 REST 转换为内部 gRPC 转发至 `CubeMaster` |
| **控制面** | **CubeMaster** | Go | 无状态多副本 (`:8089`) | 集群调度与生命周期编排中枢；维护 DB 状态与 Redis 路由/分布式锁；向各节点 `Cubelet` 发起 gRPC 调度与操作 |
| **控制面** | **CubeTemplateCenter** | Go | 独立构建服务（S3 模式下可多副本） | 承接模板 `from-image` 构建数据面（拉取 OCI 镜像、构建 `ext4` rootfs、上传 S3、`tpl merge` 迁移）；**不直连 Cubelet** |
| **控制面** | **CubeOps / WebUI** | Go / Nginx | 控制面多副本 (`:3010` / WebUI `:12088`) | 节点注册与心跳管理、配额下发、离线组件包仓库、版本矩阵管理；维护节点实时 IP 到 Redis `node:endpoint` |
| **边缘入口** | **CubeProxy** | OpenResty (Nginx + Lua) | 无状态多副本 | 沙箱业务流量反向代理（支持 Host 模式与 Path 模式）；校验访问令牌；查无拨号路由时请求 `CubeMaster` 自动唤醒 |
| **计算节点** | **Cubelet** | Go | 每计算节点单实例 | 单节点全生命周期总控；对接 `containerd`/`CubeShim`；调用 `cubestorcli`/`CubeCoW` 管卷；初始化并更新 `CubeVS` BPF Map；本地观测入站流量触发超时与执行存活探针 |
| **计算节点** | **OpsAgent** | Go | 每计算节点守护进程 (`:8890`) | `CubeOps` 与 `Cubelet` 之间的受控配置落盘代理；Push/Pull 双路径对账配额，带超卖红线校验与原子写盘 |
| **虚拟化层** | **CubeShim** | Rust (`containerd-shim-rs`) | 每沙箱一个 `containerd-shim-cube-rs` | 实现 `containerd Shim v2` 接口 + `shimapi` 扩展动作；管理 VMM 启停/恢复/原地快照；通过 `ttrpc/vsock` 对话 Guest 内 `cube-agent` |
| **虚拟化层** | **CubeHypervisor** | Rust (`rust-vmm` / KVM) | 每沙箱一个轻量 VMM 进程 | 基于 Cloud Hypervisor 深度裁剪定制；创建 KVM MicroVM、配置 vCPU/内存/virtio 设备（blk/net/vsock/fs），启用 `seccomp` 隔离 |
| **存储层** | **CubeCoW / Cubestor** | Rust (XFS + JuiceFS) | 库 (`cubecow`) + 常驻 `cubestord` + `cubestorcli` | 本地借助 XFS `FICLONE` 实现 `O(1)` 零拷贝克隆与增量脏页追踪；跨机通过 `cubestord` 叠加本地 XFS 与共享 JuiceFS，经 NVMe/NBD 导出块设备 |
| **网络层** | **CubeVS** | C (eBPF TC) + Go 控制面 | 内核态 3 个 TC BPF 程序 + 固定 `/sys/fs/bpf` Map | 纯 eBPF 虚拟交换与安全策略：每沙箱独立 TAP、SNAT/DNAT、有状态 Conntrack、LPM-Trie CIDR/域名策略、端口映射、Hairpin 互访与 ARP 代理 |
| **安全网关** | **CubeEgress** | OpenResty (Nginx + Lua) | 每计算节点 host-network 容器 (`:8080` / `:8443`) | 透明 L7 出网代理（TPROXY + 预置根 CA 实现 TLS MITM）；按 SNI/Host/Method/Path 过滤、动态注入凭据头、输出 JSONL 审计日志 |
| **Guest 内** | **cube-agent** | Rust | MicroVM 内基础设施守护进程 | 源自 Kata Agent；经 `virtio-vsock` 承载 `ttrpc`，负责容器进程创建、信号、stdio 代理与文件系统冻结（`guest.fs_freeze`） |
| **Guest 内** | **envd / cube-envd** | Go（默认）/ Rust（可选） | MicroVM 内监听 `:49983` | 面向 E2B SDK 的业务数据面守护进程；提供 HTTP/Connect 命令执行、PTY、文件读写/上传下载/目录监听与 `/health` 健康检查 |
| **K8s 编排** | **cube-node-operator** | Go（仅 K8s 计算面） | 主备双副本（K8s Lease 选主） | 管理计算节点 Pod 蓝绿/分批升级、PDB 保护，升级前自动触发沙箱暂停并等待共享存储上传完成 |

---

## 三、跨组件通信协议与共享状态契约

### 3.1 控制面与数据面通信矩阵

| 调用方 | 被调方 | 通信协议 / 载体 | 典型交互内容 |
| :--- | :--- | :--- | :--- |
| `SDK / Client` | `CubeAPI` | HTTP/REST（E2B 兼容） | 沙箱 CRUD、`pause`、`connect`、`set_timeout`、快照/克隆/回滚 |
| `SDK / Client` | `CubeProxy` | HTTP / HTTPS / WebSocket / Connect | 命令执行、PTY、文件传输（`:49983`）、访问沙箱内任意暴露端口 |
| `CubeAPI` | `CubeMaster` | gRPC | 透传生命周期与管控请求，无本地缓存 |
| `CubeMaster` | `CubeTemplateCenter` | HTTP REST（双向回调） | `POST /tc/api/v1/build`、`/artifact/upload`、`/artifact/delete`；TC 完成后回调 `POST /internal/template/jobs/:id/status` |
| `CubeMaster` | `Cubelet` | gRPC（含多地址自动故障转移） | `RunCubeSandbox`、暂停/恢复、快照、分发模板、查询 `UploadStatus` |
| `CubeProxy` | `CubeMaster` | HTTP / 内部唤醒 API | 鉴权通过但 Redis 无拨号路由时请求唤醒 `paused` 沙箱 |
| `CubeOps` | `OpsAgent` | HTTP (`:8890` Push / `:3010` Pull) | 下发节点配额 spec、定时 300s 拉取对账防漂移 |
| `Cubelet` | `containerd` → `CubeShim` | Containerd gRPC / Shim v2 ttrpc | `Create / Start / Kill / Delete`；自定义动作走 `UpdateTask` + `annotations`（`shimapi`） |
| `CubeShim` | `cube-agent` (Guest) | `ttrpc` over `virtio-vsock` | 容器拉起、信号、stdio 转发、冻结文件系统（`fs_freeze`） |
| `Cubelet` | `cubestord` | `cubestorcli`（控制）/ 内核 `/dev/nvmeXnY` 或 NBD（数据） | `prepare / clone / attach / detach / sync`；VMM 运行期块 I/O 直连 `cubestord` |
| `Cubelet` | `CubeVS` | `bpf()` syscall 操作 `/sys/fs/bpf/` Map | 注册 TAP、写入 CIDR/域名 LPM Trie、写入 DNS 学习 IP、维护端口映射、每 5s 清理超时会话 |

### 3.2 Redis 统一命名空间与跨服务契约

CubeSandbox 多个服务（`CubeMaster`、`CubeOps`、`CubeProxy`）共享同一 Redis 实例，通过严格的命名规范解耦跨服务契约：

```text
cube:{ver}:{scope}:{resource}[:{sub}...]:{id}
```

* **`scope` 划分**：`master`（CubeMaster 私有）、`proxy`（CubeProxy 私有）、`api`（CubeAPI 预留）、`shared`（跨服务共享契约，由 Go `CubeMaster/pkg/base/rediskey` 与 Lua `CubeProxy/lua/redis_keys.lua` 集中构造，变更须多端协同）。

| Key 模式 | 数据结构 | 写入方 | 读取方 | TTL 策略与协作语义 |
| :--- | :--- | :--- | :--- | :--- |
| `cube:v1:shared:sandbox:proxy:{sandboxID}` | Hash | CubeMaster | CubeProxy | 无 TTL（销毁时 `DEL`）；存 `HostID`、`HostIP`、`SandboxIP`、`{containerPort}: hostPort`、鉴权令牌。**暂停/驱逐时仅删除拨号字段，保留鉴权字段供唤醒校验** |
| `cube:v1:shared:node:endpoint` | Hash | CubeOps | CubeProxy | 无 TTL；`{nodeID} -> HostIP`。CubeOps 注册/心跳时 `HSET`，CubeProxy 本地缓存固定 10s TTL |
| `cube:v1:shared:sandbox:lifecycle:meta` | Hash | CubeMaster | CubeMaster / 共享 | `{sandboxID} -> JSON`（超时时间、`on_timeout`、`auto_resume` 等权威策略）；**入站活跃时间戳不写 Redis** |
| `cube:v1:shared:lock:sandbox:{id}` | String | CubeMaster | CubeMaster | `SET NX EX`（pause 180s / resume & delete 120s），token 安全 Lua 解锁；多副本并发操作串行化 |
| `cube:v1:master:node:metric:{nodeID}` | Hash | CubeMaster | CubeMaster | 刷新式 TTL（默认 600s）；存 CPU/内存配额用量、`mvm_num`、网卡队列与磁盘使用率，供调度器打分 |
| `cube:v1:master:sandbox:route-owner:*` | String | CubeMaster | CubeMaster | 同时按 `id:{HostID}` 和 `ip:{HostIP}` 双登记；利用单 key Lua 原子脚本检测端口/IP 复用并驱逐残留旧路由，防止流量串到别的沙箱 |
| `cube:v1:master:sandbox:route:events` | Stream | CubeMaster | CubeMaster（各副本） | `MAXLEN ~ 100000`；路由变更时 `XADD`，广播各副本立即失效本地路由缓存 |

### 3.3 计算节点端口三段物理隔离

为彻底消除宿主机自身网络、入站代理端口映射与出站 SNAT 端口碰撞，每台计算节点的端口空间被硬性切分为互不重叠的三段：

| 端口范围 | 归属子系统 | 用途与隔离收益 |
| :--- | :--- | :--- |
| `10000 – 19999` | 宿主机内核 (`ip_local_port_range`) | 宿主机本地进程出站临时端口 |
| `20000 – 29999` | **Cubelet / CubeVS (`remote_port_mapping`)** | 沙箱对外暴露端口映射专用段（供 `CubeProxy` 拨号），仅支持运行时自动分配（`HostPort=0`） |
| `30000 – 65535` | **CubeVS (`from_cube` SNAT)** | 沙箱出站 SNAT 源端口池；与 `20000–29999` 零重叠，确保 Hairpin 回包在网卡 ingress 不会误命中 `remote_port_mapping` |

---

## 四、核心协作链路深度拆解

### 4.1 链路一：沙箱创建与毫秒级热恢复

```mermaid
sequenceDiagram
    participant SDK as "客户端 / SDK"
    participant API as "CubeAPI"
    participant Master as "CubeMaster"
    participant Redis as "Redis"
    participant Cubelet as "Cubelet"
    participant Stor as "Cubestor / CubeCoW"
    participant Shim as "CubeShim + Hypervisor"
    participant VS as "CubeVS (eBPF)"

    SDK->>API: "POST /sandboxes (E2B REST)"
    API->>Master: "gRPC CreateSandbox"
    Master->>Master: "基于 node:metric 与模板/机型亲和选点"
    Master->>Cubelet: "gRPC RunCubeSandbox"
    Cubelet->>Stor: "prepare(按需4KiB头) -> clone(O(1)派生rootfs) -> attach(挂盘+复用只读memory)"
    Cubelet->>Shim: "containerd Shim v2: Create + Start"
    Shim->>Shim: "CubeHypervisor launch_vmm() -> restore_vm() 从内存快照恢复"
    Shim-->>Cubelet: "MicroVM 就绪 (vsock/cube-agent 连通)"
    Cubelet->>VS: "AddTAPDevice + AttachFilter(from_cube) + 写入 LPM 策略 + 分配 hostPort"
    Cubelet-->>Master: "返回 SandboxIP 与端口映射表"
    Master->>Redis: "Lua 脚本原子写 sandbox:proxy / route-owner / lifecycle:meta"
    Master-->>API: "返回 sandbox_id + 元数据"
    API-->>SDK: "201 Created"
```

* **关键机制**：
  1. 预热模板已经完成了内核引导、rootfs 挂载与 `envd` 初始化并落盘内存快照；创建沙箱实质上是 **O(1) 克隆 rootfs 卷 + 复用模板只读 memory 卷 + VMM 内存恢复**，因此能够压进 `<60–100ms`。
  2. 同一节点上基于同一模板启动的多个沙箱共享同一份只读模板 memory 块设备与宿主机 OS Page Cache，仅在写入时触发 Copy-on-Write，极大降低单机内存占用。

---

### 4.2 链路二：数据面入站请求与双模式路由

业务执行请求（`commands.run`、`files.write`、访问沙箱内 Web 服务）**完全绕过 CubeAPI 和 CubeMaster**，形成极短的数据面路径：

1. **入口解析**：`CubeProxy`（OpenResty）支持两种共享同一份 Redis 元数据的路由模式：
   * **Host 模式**：解析 `Host` 头 `<port>-<sandbox_id>.<domain>`；
   * **Path 模式**：解析 URL `/sandbox/<sandbox_id>/<port>/...`（适配不便配置泛解析 DNS 和通配符 TLS 的私有化场景）。
2. **两级寻址（抗节点 IP 漂移）**：
   * `CubeProxy` 先读 `cube:v1:shared:sandbox:proxy:{sandboxID}`，校验 `AllowPublicTraffic` / `TrafficAccessToken`，拿到 `HostID` 与 `{containerPort} -> hostPort`。
   * 再查 `cube:v1:shared:node:endpoint[HostID]`（本地共享内存缓存 10s），得到计算节点最新 IP（缺失时降级用路由中记录的 `HostIP`）。
3. **eBPF 线速转发**：
   * 流量发往 `<NodeIP>:<hostPort>`，在宿主机物理网卡 TC ingress 命中 **`from_world` eBPF**。
   * `from_world` 查询 `remote_port_mapping[hostPort]`，**不创建连接追踪会话表项**（长连接下保持会话 Map 精简），直接将目标 DNAT 为 `169.254.68.6:<containerPort>` 并重定向至沙箱 TAP，直达 Guest 内的 `envd`（`:49983`）或业务服务。
   * **同机互访特判**：同机沙箱之间，优先直连对端 `SandboxIP:containerPort`（经 `cube-dev` 的 `from_envoy`）；若调用方不感知拓扑、直接访问 `NodeIP:hostPort`，`from_cube` 会自动识别并执行 **eBPF Hairpin 环回**（先 SNAT 再通过 `BPF_F_INGRESS` 注入主网卡 ingress 交给 `from_world` 做 DNAT），不依赖物理交换机 hairpin 能力。

---

### 4.3 链路三：空闲超时、AutoPause 与 AutoResume 透明唤醒

```mermaid
sequenceDiagram
    participant Client as "客户端"
    participant Proxy as "CubeProxy"
    participant Redis as "Redis"
    participant Master as "CubeMaster"
    participant Cubelet as "Cubelet"

    Note over Cubelet: "1. 本地观测映射端口入站 TCP 流量 (不写 Redis)"
    Cubelet->>Master: "上报空闲到期候选 (超过 timeout)"
    Master->>Redis: "获取 sandbox 分布式锁 (TTL 180s)"
    Master->>Cubelet: "指令暂停 (若存在未关闭 exec 会话则拒绝)"
    Cubelet->>Cubelet: "冻结 VM -> 增量落盘脏页与 rootfs -> 销毁 VMM"
    Cubelet-->>Master: "本地暂停完成 (后台异步 sync 至 share)"
    Master->>Redis: "Lua 摘除 sandbox:proxy 拨号字段 + XADD route:events"
    Master->>Redis: "释放分布式锁"

    Note over Client,Proxy: "2. 沙箱已暂停，新请求到达 (auto_resume=true)"
    Client->>Proxy: "HTTP 请求 (携带访问令牌)"
    Proxy->>Redis: "查 sandbox:proxy -> 鉴权通过，但无拨号路由"
    Proxy->>Master: "触发 AutoResume 唤醒请求"
    Master->>Redis: "校验 lifecycle:meta (auto_resume) + 加分布式锁 (TTL 120s)"
    Master->>Cubelet: "原节点本机恢复 (或跨机恢复)"
    Cubelet-->>Master: "恢复完成，返回新端口映射"
    Master->>Redis: "Lua 重写 sandbox:proxy 与 route-owner + 广播失效事件"
    Master-->>Proxy: "唤醒成功"
    Proxy->>Cubelet: "按新路由透明转发原始请求"
    Cubelet-->>Client: "返回业务响应"
```

* **设计巧思**：
  * **避免 Redis 写放大**：空闲计时由 `Cubelet` 在节点本地基于入站 TCP 流量维护，而不是让 `CubeProxy` 每来一个 HTTP 请求就刷新一次 Redis。
  * **并发冲突明确语义**：同一沙箱正在暂停/恢复/清理残留时，并发请求会因分布式锁直接得到 **`HTTP 503` + `Retry-After: 2`**，客户端按标准退避重试即可；删除 `paused` 沙箱时直接清理快照和元数据，**不唤醒 VM**。
  * **灵活的暂停配额释放（`paused_resource_release_ratio`）**：取值 `[0, 1]`，控制暂停后释放多少比例的调度配额回调度器——纯本地 XFS 默认 `0.0`（保原机必能恢复），共享存储全新集群默认 `1.0`（极限超卖，原机满载时自动跨机恢复）。

---

### 4.4 链路四：快照、克隆与 Cubestor 跨机分层存储

CubeSandbox 演进出三种存储后端：纯本地 **XFS**（极致低延迟、不可跨机）、纯 **JuiceFS**（原生跨机、运行期受 FUSE 性能拖累），以及最新的 **Cubestor 混合分层存储**：

```mermaid
flowchart LR
    subgraph NodeA["计算节点 A (源节点)"]
        VMM_A["MicroVM (VMM)"] <-->|"NVMe / NBD (/dev块设备)"| DaemonA["cubestord (Overlay 合成引擎)"]
        CubeletA["Cubelet"] -->|"cubestorcli prepare/clone/attach/sync"| DaemonA
        DaemonA <-->|"热读写 / 脏块 / FOLLOW 复用父卷 Page Cache"| LocalA["本地 XFS (local)"]
    end

    Share["JuiceFS 共享基线层 (share)"]

    subgraph NodeB["计算节点 B (跨机目标节点)"]
        DaemonB["cubestord (Overlay 合成引擎)"] <-->|"NVMe / NBD"| VMM_B["MicroVM (VMM)"]
        CubeletB["Cubelet"] -->|"cubestorcli prepare(仅4KiB头)/clone/attach"| DaemonB
        DaemonB <-->|"按需缓存 copy-up"| LocalB["本地 XFS (local)"]
    end

    DaemonA -.->|"仅在 Pause/Snapshot 时增量 sync 上传脏块"| Share
    Share -.->|"Read Miss 按需穿透拉块"| DaemonB
```

* **三大关键工程优化**：
  1. **同步本地提交 + 异步跨机发布**：`pause()` 与 `create_snapshot()` 在本地 XFS 完成脏页刷盘和卷克隆后**立刻返回 API**（毫秒级，此时 `remote_status=inprogress`，本机立即可用）；随后后台由 `cubestorcli sync` 按变更位图（Delta Bitmap）仅将真正写脏的块增量同步至 `share`，跳过纯缓存块；`CubeMaster` 轮询 `UploadStatus` 完成后置为 `remote_status=ready`，允许跨机调度。
  2. **`FOLLOW` 跨卷复用父卷 Page Cache（突破 XFS `FICLONE` 冷读瓶颈）**：
     * **根因**：Linux 内核 Page Cache 按 `(inode, offset)` 索引。XFS `FICLONE` 虽然零拷贝共享底层物理 Extent，但克隆会产生**全新 `inode`**，导致恢复时新 `inode` 上 Page Cache 全空，大量未改写的温热页被迫重新走磁盘冷读。
     * **方案**：暂停时保持 memory 块设备继续挂接（留住页缓存）；对不可变父卷克隆时启用 `cubestorcli clone --follow true`，子卷记录父卷 `base_uuid` 并清零变更位图。恢复读盘时，凡变更位为 `0` 的未改写块，`cubestord` **直接通过父卷 fd（原父卷 inode）读取**，将磁盘冷读变为纯内存 Page Cache 命中，同时避免多副本重复占满宿主机页缓存。
  3. **跨机零预下载恢复**：目标节点 B 调度前置校验 `remote_status=ready` 与 CPU/内核兼容性，调用 `cubestorcli prepare` 仅拷贝 4 KiB 头部元数据即可挂载启动，运行期缺页按需从 `share` 拉块并渐进 copy-up 到本地 XFS。

---

### 4.5 链路五：CubeVS 纯 eBPF 隔离与 CubeEgress 零信任出网

CubeVS 彻底摒弃了 Linux Bridge、OVS 和随租户数线性膨胀的 iptables NAT 规则，由 **三个挂载在 TC 层的 eBPF 程序** + **六组固定在 `/sys/fs/bpf/` 的共享 Map** + **Go 控制面库** 组成：

| eBPF 程序 | 源文件 | 挂载点 | 方向 | 核心职责 |
| :--- | :--- | :--- | :--- | :--- |
| **`from_cube`** | `mvmtap.bpf.c` | 每个沙箱 TAP 的 TC ingress | 沙箱 → 宿主机 | ARP 代理（应答 `169.254.68.5`）、三级策略校验、DNS 查询跟踪、普通出网 SNAT（`30000–65535`）、L7 流量打 `skb->mark` 重定向至 `cube-dev`、Hairpin 环回 |
| **`from_world`** | `nodenic.bpf.c` | 宿主机主网卡的 TC ingress | 外部 → 宿主机 | 查 `ingress_sessions` 执行反向 NAT 回沙箱、截获可学习 DNS A 应答交 `Cubelet`、查 `remote_port_mapping` 执行入站 DNAT |
| **`from_envoy`** | `localgw.bpf.c` | `cube-dev` 的 TC egress | 宿主机 → 沙箱 | 将 `CubeEgress` 回包（保留真实远端源 IP）或宿主机存活探针（源改为网关 `169.254.68.5`）DNAT 至 `169.254.68.6` 并送入目标 TAP |

**出站流量完整分流链路**：

```mermaid
flowchart TB
    VM["MicroVM (源 IP 169.254.68.6)"] -->|"TAP 网卡"| FromCube["from_cube (TC ingress)"]
    FromCube --> CheckGlobal{"1. 命中 global_deny_out?"}
    CheckGlobal -->|"是 (最高优先级)"| Drop["直接丢弃 / RST"]
    CheckGlobal -->|"否"| CheckAllow{"2. 查沙箱 allow_out_v3 LPM-Trie"}

    CheckAllow -->|"命中 L7_REQUIRED 规则"| Mark["打 skb->mark (HTTP/HTTPS) 并送 cube-dev"]
    Mark --> TProxy["iptables mangle/PREROUTING TPROXY"]
    TProxy --> Egress["CubeEgress (OpenResty :8080/:8443 MITM)"]
    Egress -->|"SNI/Host/Path 校验 + 注入 Authorization + 落盘 JSONL 审计"| ExtL7["外部上游 API (密钥不入沙箱)"]
    ExtL7 -->|"IP_TRANSPARENT 保留远端源 IP"| FromEnvoy["from_envoy (cube-dev TC egress DNAT)"]
    FromEnvoy -->|"重定向回 TAP"| VM

    CheckAllow -->|"命中直连放行 / 未命中 deny_out"| SNAT["SNAT (jhash 选 IP + 端口 30000-65535) + 写双会话表"]
    SNAT --> NIC["宿主机物理网卡"]
    NIC <--> ExtL4["外部网络"]
    NIC --> FromWorld["from_world (TC ingress 反向 NAT)"]
    FromWorld -->|"若为可学习 DNS A 应答"| DNSLearn["交 Cubelet 写入 allow_out_v3(含TTL) 后再注入 TAP"]
    FromWorld -->|"普通回包"| VM
```

* **两个极细的工程保障**：
  * **DNS 学习的原子性**：当沙箱配置了基于域名的白名单（如 `*.qq.com`，存于反转域名 LPM-Trie `dns_allow_v2`）时，`from_world` 捕获到匹配的 DNS A 应答后**不直接放回沙箱**，而是先交给 `Cubelet` 把解析出的 IP 写进 `allow_out_v3`（带 DNS TTL 过期时间），再由 Cubelet 把 DNS 帧注入 TAP——避免出现“沙箱收到 DNS 应答后立即发 SYN 却因内核白名单尚未写入而被误杀”的竞态。
  * **未启用域名策略零开销**：沙箱元数据带 `dns_policy_flags` 总闸门，未配域名规则的沙箱完全跳过 DNS 报文解析，走普通 UDP NAT 快路径。

---

### 4.6 链路六：模板构建与分发（CubeTemplateCenter 解耦）

早期架构中，镜像拉取、解包、`mkfs.ext4` 都在 `CubeMaster` 进程内完成，带来特权暴露（loop-mount 需 root）和 CPU/IO 尖峰抖动管控面延迟的问题。CubeSandbox 已将其拆分为独立的 **`CubeTemplateCenter` (TC)**：

1. **职责边界清晰**：
   * **`CubeMaster`** 拥有全部业务状态写入（`job`、`definition`、`replica`、`alias`）以及全部 `Cubelet` gRPC 连接池。
   * **`CubeTemplateCenter`** 不初始化任何 `Cubelet` 连接池，只负责构建/迁移 artifact（本地 ext4 文件或 S3 对象）与物理清理。
2. **协作流转**：
   * `CubeMaster` 持久化幂等 Job（不变量：同一模板规格最多 1 个 `PENDING/RUNNING` Job）→ 调用 `POST /tc/api/v1/build` 提交构建。
   * `TC` 拉镜像 → 构建 ext4 rootfs → 上传 S3 后**立即删除本地中间副本**（避免构建机磁盘膨胀）→ 回调 `CubeMaster` 的 `POST /internal/template/jobs/:job_id/status`。
   * `CubeMaster` 收到 `BUILT` 后执行 Resume 流水线：注册 artifact → 向目标节点 `Cubelet` 下发分发指令 → 节点下载并冷启动生成内存快照 → 写模板 `READY` 终态。

---

### 4.7 链路七：节点运维、配额防漂移与高可用容灾

* **控制面 HA**：`CubeAPI`、`CubeMaster`、`CubeTemplateCenter`、`CubeOps` 均默认 `replicas >= 2`，全部依赖外部 HA 数据库（MySQL MGR / PG Patroni）、HA Redis（Sentinel / Cluster）和外部对象存储（S3/COS）；`cube-node-operator` 双副本通过 K8s Lease 选主。
* **节点配置防漂移（CubeOps ↔ OpsAgent ↔ Cubelet）**：
  * 运维修改集群/单节点配额时，`CubeOps` 实时 **Push** 到计算节点 **`OpsAgent` (`:8890`)**；同时 `OpsAgent` 每 **300s 定时 Pull** 权威配置纠正人工手改造成的漂移。
  * `OpsAgent` 在写入前强制执行超卖红线校验（CPU ≤ 20x / 内存 ≤ 3x），备份最近 5 份旧配置，并通过 `tmp -> fsync -> rename -> 读回校验` 原子写入 `Cubelet/dynamicconf/conf.yaml`。
* **计算节点硬件宕机防脑裂**：
  * 心跳 15s 超时即标为 `(down)` 停止新调度，但平台**故意禁止自动跨机驱逐**——防止机器只是网络闪断、仍在后台写共享存储引发双写脑裂。
  * 必须由运维确认物理断电/断网隔离后，手动执行 `cubeopscli node mark-down <id>` 与 `cubeopscli node evacuate <id> --confirm-host-down`，对共享存储沙箱在健康节点执行**冷重启重建**（保留原沙箱 ID 和持久化磁盘，不要求 CPU/内核一致）。

---

## 五、Guest 侧双守护进程与 Shim 能力扩展机制

### 5.1 `cube-agent` 与 `envd` / `cube-envd` 的职责切分

CubeSandbox 在 MicroVM 内部采用**双守护进程**架构，将“虚拟化/容器运行时基础设施”与“上层 Agent SDK 协议”彻底解耦：

| 维度 | `cube-agent` | `envd`（上游 Go 默认） / `cube-envd`（自研 Rust 可选） |
| :--- | :--- | :--- |
| **定位** | 虚拟化/容器运行时底座代理（源自 Kata Agent） | 面向 AI Agent / E2B SDK 的业务数据面守护进程 |
| **通信通道** | `virtio-vsock` 承载 `ttrpc`（宿主 `CubeShim` 直连） | TCP `:49983` 承载 HTTP / Connect（经 `CubeProxy` + `CubeVS` 到达） |
| **核心能力** | 容器 `Create/Start/Exec/Kill/Delete`、信号与 stdio 代理、快照前文件系统冻结（`guest.fs_freeze`） | `/init` 环境初始化、Shell 命令与 PTY、文件元数据/监听/HTTP 上传下载、`/health` 存活探针、进程 cgroup v2 分组 |
| **演进收益** | 牢牢守住 KVM/containerd 基础设施契约，稳定极少变动 | 上层 SDK 协议演进或 Go/Rust 实现切换只需替换模板内 `/usr/local/bin/envd`，不影响底层虚拟化栈 |

### 5.2 `CubeShim` 的 `shimapi` 扩展与编译期能力声明

MicroVM 沙箱存在大量标准容器运行时（OCI / CRI）没有的扩展原语（如原地快照回滚、热插拔 `virtiofs`、仅文件系统捕获等）。CubeSandbox 的做法非常干净：

1. **协议扩展零侵入**：不修改 `containerd` 本身，而是借道标准 Shim v2 的 `UpdateTaskRequest.annotations`，约定 `cube.shimapi.update.action` 字段由 `CubeShim` 的 `update_ext::update_route()` 路由分发。
2. **编译期自声明能力（解决滚动升级兼容性）**：构建产物时直接执行二进制生成静态声明文件：
   ```bash
   containerd-shim-cube-rs --print-capabilities > capabilities.json
   cube-agent --print-capabilities > capabilities.json
   ```
   `Cubelet` 创建/操作沙箱时直接读取组件目录里的 `capabilities.json`，**不在创建热路径做任何运行时探测（zero-probe create path）**，且配合编码错误前缀（如 `shim_error_pause_busy:`）兼容新旧版本混跑。

---

## 六、与 Yuling（御灵）架构对照与工程借鉴

对照当前工作区 [docs/architecture.md](architecture.md) 与 [docs/api-design.md](api-design.md) 中的 **Yuling 2.0（「Go `yl-master` / `yl-proxy` / `yl-egress` / `ylet` → `containerd` → Rust `yl-shim` (`ttrpc`) → `yl-vmm` / `yl-cow` / `yl-net` + Rust `yl-agent`」）** 架构，两者已全面对齐 `containerd-shim-v2` 工业分层，同时在技术栈收敛与控制面工程化上各有侧重：

| 架构维度 | CubeSandbox（v0.9.x 生产集群） | Yuling 2.0（当前演进架构） | 借鉴与演进落地 |
| :--- | :--- | :--- | :--- |
| **语言栈与服务拆分** | 3 栈混编：Go (`Master`/`Cubelet`/`TC`/`Ops`) + Rust (`API`/`Shim`/`VMM`/`Cubestor`) + Lua/OpenResty (`Proxy`/`Egress`) | **纯 Go + Rust 双栈**：`yl-master` 逻辑拆分（`onex` 三层 + `scheduler`/`controller`）、部署先合后分；`yl-proxy`/`yl-egress`/`yl-builder` 统一用纯 Go | 摒弃 OpenResty/Lua 第三运行栈；同时充分吸收 `CubeMaster` 无状态化、`CubeTemplateCenter` 特权构建隔离与 `Redis` 共享命名空间契约（在 Go 侧由单一 `internal/coordkey` 包强类型共享） |
| **虚拟化与容器运行时** | `Cubelet` → `containerd` → `CubeShim` (`--print-capabilities` + `UpdateTask` 扩展) → `RustVMM` | `ylet` → `containerd` → `yl-shim` (`containerd-shim-yuling-v2`，统一 `ttrpc` `ShimExtService` + `--print-capabilities`) → `Hypervisor` Trait（M1 Firecracker → M5 `rust-vmm`） | 已吸收 `--print-capabilities` 编译期零探测机制；每沙箱 `yl-shim` 复用 `ttrpc` 栈保持 `<3 MiB` RSS，并原生具备 K8s `RuntimeClass` 双栖能力 |
| **数据面入口与分流** | `CubeProxy`（Host/Path 双模式）直连 `NodeIP:hostPort` → `CubeVS` → VM，完全绕过 `Cubelet` | `yl-proxy`（纯 Go，零 Gin）直连 `NodeIP:hostPort` → `yl-net` → VM；Agent 指令走节点 `vsock` 数据隧道直连 `yl-shim`，**彻底绕过 `ylet` 控制面** | 已将“数据面零中转绕过节点控制代理”固化为 Yuling 2.0 架构红线，并采纳 Host/Path 双路由模式 |
| **Guest 侧架构** | 双进程（`cube-agent` `vsock` + `envd` TCP `:49983`） | 单 Rust 静态 PID 1 `yl-agent`（`~520 KiB` musl，`vsock` 多路流式帧 + cgroup2 隔离），保留模板内可选原生 `envd` 逃生舱 | 守住单进程低内存与无网络依赖的带外控管优势，同时兼容 E2B `envd` 生态 |
| **存储与页缓存优化** | 本地 XFS `FICLONE` + `Cubestor`（`local`+`share` Overlay + **`FOLLOW` 复用父卷 Page Cache**） | `crates/yl-cow`（XFS `FICLONE` + **父卷只读基线 fd 复用 / `UFFD_FEATURE_MINOR_SHMEM`** + 增量脏页快照 + 同步本地提交/异步远端同步） | **核心借鉴**：提前规避 XFS `FICLONE` 新 `inode` 导致的 Page Cache 冷读瓶颈，并解耦本地毫秒级快照提交与后台远端同步 |
| **网络与零信任出网** | `CubeVS`（3 段 TC eBPF，三段端口隔离 `10k-19k / 20k-29k / 30k-65k`，DNS 原子学习）+ `CubeEgress`（OpenResty TPROXY MITM） | `crates/yl-net`（M1 起即固化三段端口物理隔离 + `netns` NAT，M4 升级 3 段 TC eBPF）+ 纯 Go `yl-egress`（透明 DNS + TLS MITM 凭证代注） | 从 M1 起固化三段端口隔离规范，避免后期引入 eBPF Hairpin 时重做网络规划 |
| **空闲检测、状态协同与防脑裂** | `Cubelet` 本地观测入站 TCP 流量；Pause 摘除拨号路由保留鉴权；Redis Stream 失效广播；宕机**禁止自动跨机驱逐** | 节点本地空闲观测 + `yl-master` 双存储（`MetadataStore` + `CoordStore`）+ K8s 风格 `controller/` Reconciler + 无 Fencing 不自动迁出共享存储沙箱 | 结合 CubeSandbox 防脑裂与防 Redis 写放大实践，以及 K8s 水平触发调谐自愈能力 |
