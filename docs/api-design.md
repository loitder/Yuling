# Yuling 跨语言 API 契约治理与协议分层设计（ADR-002）

> **状态**：已采纳并落地（M0.5 边界对齐 & Yuling 2.0 校准基线）  
> **关联文档**：[Yuling 总体架构设计与工程路线图（v2.0）](architecture.md) · [CubeSandbox 架构深度剖析](cubesandbox-architecture-research.md)  
> **核心结论**：Yuling 采用 **「北向 OpenAPI/MCP + 集群级标准 gRPC + 节点内每沙箱 `ttrpc` + 客体同构 `virtio-vsock` 流式帧」** 的四层协议体系。所有内部 RPC 以 `api/proto/` 为**单一事实来源（SSOT）**，Go 侧通过 `buf v2`（`protoc-gen-go` + `protoc-gen-go-grpc` + `protoc-gen-go-ttrpc`）生成，Rust 侧通过纯 Rust `ttrpc-codegen` 在编译期生成，彻底消除双写漂移、消除系统级 `protoc` 依赖，并让每沙箱 Rust `yl-shim` 保持零 `tonic`/`hyper`/`h2` 负担。

---

## 一、背景与问题定义

在 Yuling 的「Go 控制面/节点编排 + Rust 每沙箱隔离运行时 + Rust Guest PID 1」分层架构中，早期 M0 原型曾采用手写 JSON over UDS，随后演进为 Rust `ylet` (`tonic` gRPC)，但随着架构对齐 `containerd-shim-v2` 工业标准，暴露出三类必须统一治理的问题：

1. **双写漂移风险**：Go 与 Rust 两侧各自手写 Wire 结构体缺乏编译期契约校验，极易产生字段名、错误码或枚举漂移。
2. **每沙箱 Shim 内存膨胀**：若在每沙箱常驻的 `containerd-shim-yuling-v2` 中同时加载 `containerd-shim` 自带的 `ttrpc` 与 `tonic`/`hyper`/`h2` 两套 RPC 运行时，会显著推高二进制体积与单沙箱常驻 RSS。
3. **控制面与数据面协议边界不清**：控制面生命周期 RPC（幂等、强类型）与高频数据面流（业务端口反代、长连接 `Exec`/PTY/大文件传输）传输特征截然不同，必须分层选型。

### 行业标杆对照

| 参考项目 | 跨语言栈 | 对外北向 API | 对内跨语言 RPC |
| :--- | :--- | :--- | :--- |
| **CubeSandbox** (`TencentCloud/CubeSandbox`) | Go (`CubeMaster`/`Cubelet`) + Rust (`CubeAPI`/`CubeShim`) + Lua (`CubeProxy`) | `openapi.yml`（E2B 兼容 REST） | `pkgs/proto/`（gRPC）+ `CubeShim`（`ttrpc` over UDS） |
| **E2B** (`e2b-dev/infra`) | Go / TS / Python | `spec/openapi.yml` | `.proto` + ConnectRPC / gRPC（`buf` 生成） |
| **Yuling 2.0（本文方案）** | 纯双栈：Go (`yl-master`/`yl-proxy`/`yl-egress`/`ylet`/`ylctl`) + Rust (`yl-shim`/`yl-agent`) | 北向 HTTP/JSON + Streamable MCP（M3 沉淀 `api/openapi/e2b-v1.yaml`） | **Go↔Go 集群层走标准 gRPC**；**唯一 Go↔Rust 跨语言边界收敛至 `ttrpc` over UDS**；客体层共享 Rust `crates/yl-proto` |

---

## 二、四层协议与 IDL 分层架构

Yuling 按**调用边界的语言异构性、是否位于热路径、以及每沙箱常驻内存约束**，将全链路协议划分为四个正交层级：

```mermaid
flowchart LR
    subgraph External["外部客户端与 AI Agent"]
        SDK["E2B SDK / MCP Client"]
        CLI["ylctl CLI (Go)"]
    end

    subgraph Tier0["Tier 0: 北向控制面 & 数据面入口 (Go)"]
        API["yl-master handler/http\n(Gin + pkg/httpx: E2B REST / MCP)"]
        PROXY["yl-proxy (原生 net/http + h2c)\nHost/Path 路由 / Wake-on-Access"]
    end

    subgraph Tier1["Tier 1: 集群级标准 gRPC (Go <-> Go, SSOT: api/proto)"]
        MASTER_P["master/v1/cluster.proto\n(ClusterService: Register / Lease)"]
        NODE_P["node/v1/*.proto\n(NodeService / SandboxService / SnapshotService)"]
    end

    subgraph NodeGo["计算节点控制代理 (Go ylet)"]
        YLET["ylet (Node API v1 Server\n+ containerd Go SDK + shimclient)"]
        CTRD["containerd"]
        YLET --> CTRD
    end

    subgraph Tier2["Tier 2: 唯一 Go <-> Rust 跨语言边界 (ttrpc over UDS)"]
        SHIM_P["shim/v1/shim_ext.proto\nGo: buf + protoc-gen-go-ttrpc\nRust: crates/yl-shim-api (ttrpc-codegen)"]
    end

    subgraph NodeRust["每沙箱 Rust 运行时 (containerd-shim-yuling-v2)"]
        SHIM["yl-shim (RSS <3 MiB, 零 tonic/hyper)\n标准 shim-v2 TaskService + ShimExtService"]
    end

    subgraph Tier3["Tier 3: 客体带外同构帧 (Rust <-> Rust)"]
        AGENT["yl-agent (PID 1, ~520 KiB musl)\nAF_VSOCK :9000 (crates/yl-proto)"]
    end

    SDK -->|"HTTP/JSON / SSE"| API
    CLI -->|"HTTP/JSON"| API
    SDK -->|"端口预览 / envd 流"| PROXY
    YLET -->|"ClusterService gRPC"| MASTER_P --> API
    API -->|"Node/Sandbox gRPC"| NODE_P --> YLET
    CLI -.->|"直连诊断 gRPC"| YLET
    CTRD <-->|"shim-v2 ttrpc"| SHIM
    YLET <-->|"ShimExtService ttrpc"| SHIM_P <--> SHIM
    PROXY ==>|"数据面直连 (绕过 ylet)"| SHIM
    SHIM <-->|"virtio-vsock 4B-BE 有界帧"| AGENT
```

### 各层级技术选型准则

| 层级 | 通信双方 | 协议与 IDL | 核心选型理由 |
| :--- | :--- | :--- | :--- |
| **Tier 0（北向对外）** | SDK / Agent / `ylctl` → `yl-master` / `yl-proxy` | HTTP/JSON（M3 引入 `api/openapi/e2b-v1.yaml`）+ Streamable MCP + WebSocket/`h2c` | 控制面在 `internal/ylmaster/handler/http` 显式建模 View DTO 与内部 Proto 解耦；数据面 `yl-proxy` 使用原生 `net/http` 直连目标节点，绕过 `ylet` |
| **Tier 1（集群与插件层）** | `yl-master` (Go) ↔ `ylet` (Go) ↔ 外部插件 | **Protobuf (`proto3`) + 标准 gRPC**（`master/v1`、`node/v1`、`plugin/v1`） | Go↔Go 一等公民；原生支持 UDS 与 mTLS HTTP/2、Server/BiDi Streaming、健康检查与 `pkg/grpcx` 统一拦截器链 |
| **Tier 2（节点运行时层）** | `containerd` / `ylet` (Go) ↔ `yl-shim` (Rust) | **Protobuf (`proto3`) + `ttrpc` over UDS**（`shim/v1/shim_ext.proto`） | **唯一 Go↔Rust 跨语言契约**；与 `containerd-shim-v2` 复用同一套极简 `ttrpc` 栈，彻底移除 Rust 侧 `tonic`/`hyper`/`h2`，守住单沙箱 `<3 MiB` RSS |
| **Tier 3（客体带外层）** | `yl-shim` (Rust) ↔ `yl-agent` (Rust) | **共享 crate `crates/yl-proto` + `virtio-vsock` 4B-BE 有界帧** | 两端同构 Rust，天然零双写；避免将 `tokio`/`ttrpc`/HTTP2 引入 Guest PID 1，守住 `~520 KiB` musl 体积与零后台 GC 脏页 |

### 为什么 Go↔Rust 边界用 `ttrpc`，而 Go↔Go 集群层用标准 gRPC？

| 维度 | 集群层（`yl-master` ↔ `ylet`）：标准 gRPC | 节点运行时层（`ylet` ↔ `yl-shim`）：`ttrpc` over UDS |
| :--- | :--- | :--- |
| **进程密度** | 每台物理机仅 1 个 `ylet` 进程 | 每台物理机可运行 `50–2000` 个 `yl-shim` 进程 |
| **网络形态** | 跨机 TCP / mTLS HTTP/2（单机支持 UDS） | 纯本机 Unix Domain Socket |
| **依赖开销** | `grpc-go` 成熟承载 mTLS、负载均衡与插件生态 | 复用于 `containerd-shim-v2`，零 `tonic`/`hyper`/`h2` 内存开销 |
| **高频流处理** | 控制面调度与中低频管控流 | 轻量控制握手后可切独立 UDS/`vsock` 字节流直连转发 |

---

## 三、单一事实来源（SSOT）目录布局与零 `protoc` 工具链

### 3.1 仓库目录布局

```text
api/
├── README.md                          # 契约目录规范说明
├── buf.yaml                           # Buf v2 lint (STANDARD) 与 breaking (FILE) 配置
├── buf.gen.yaml                       # Buf v2 Go 代码生成配置 (managed mode: go + grpc + ttrpc)
├── proto/
│   └── yuling/
│       ├── master/v1/
│       │   └── cluster.proto          # [已落地] ylet -> yl-master 节点注册/心跳/反注册 (gRPC)
│       ├── node/v1/
│       │   └── node.proto             # [已落地] yl-master/ylctl -> ylet 节点信息与诊断 (gRPC)
│       └── shim/v1/
│           └── shim_ext.proto         # [已落地] Go ylet -> Rust yl-shim 扩展服务 (ttrpc)
└── gen/
    └── go/
        └── yuling/                    # `make proto` 自动生成，严禁手改

crates/
└── yl-shim-api/                       # 纯 Rust ttrpc 契约 crate（零手写业务类型）
    ├── Cargo.toml                     # 依赖 protobuf / ttrpc; build-dep: ttrpc-codegen
    ├── build.rs                       # 纯 Rust 编译 ../../api/proto/yuling/shim/v1/shim_ext.proto
    └── src/lib.rs                     # 导出 yl_shim_api::v1::{shim_ext, shim_ext_ttrpc}
```

### 3.2 零全局 `protoc` 依赖的双栈构建机制

开发者与 CI 机器只需标准 Go 与 Rust 工具链，**无需安装系统级 `protoc` 或全局 `buf`**：

1. **Go 侧（`buf` 内置纯 Go 编译器 + 固定版本工具缓存）**
   - `Makefile` 将固定版本的 `buf`、`protoc-gen-go`、`protoc-gen-go-grpc`、`protoc-gen-go-ttrpc` 缓存在 `.tools/bin/`（不污染 `go.mod`）；
   - `buf.gen.yaml` 通过 `types` 精确约束插件作用域：`ClusterService` / `NodeService` 仅生成 gRPC 桩，`ShimExtService` 仅生成 `ttrpc` 桩；
   - `make proto-check`（集成进 `make check`）自动执行 `buf lint` 并将生成结果与 `api/gen/go/` 做 `diff -ru`，防止提交漂移。
2. **Rust 侧（纯 Rust `ttrpc-codegen` + `build.rs` 自动触发）**
   - [crates/yl-shim-api/build.rs](file:///Users/loitder/workspace/Yuling/crates/yl-shim-api/build.rs) 监听 `api/proto/yuling/shim/v1/shim_ext.proto` 变更，使用纯 Rust 解析器生成异步 `ttrpc` 代码至 `OUT_DIR`；
   - `cargo check` / `cargo clippy` / `cargo test` / `cargo-zigbuild` 均自动感知 `.proto` 变更，不向仓库提交手写或生成 Rust 桩文件。

---

## 四、契约设计规范与模块职责边界

### 4.1 Protobuf 契约编写规范

所有 `.proto` 文件均受 `api/buf.yaml` 的 `STANDARD` lint 与 `FILE` breaking 规则强约束：

1. **包与路径严格镜像**：文件位于 `api/proto/yuling/<domain>/v1/<name>.proto`，声明 `package yuling.<domain>.v1;`，由 `buf.gen.yaml` `managed` 模式映射至 `github.com/loitder/yuling/api/gen/go/yuling/<domain>/v1`。
2. **独立 Request / Response 包装消息**：即使当前入参为空（如 `GetNodeInfoRequest {}`），也必须独立建消息，禁止复用 `google.protobuf.Empty`，确保向后兼容。
3. **枚举规范**：必须包含零值哨兵 `<ENUM_NAME>_UNSPECIFIED = 0`，所有枚举值带 `<ENUM_NAME>_` 前缀。
4. **演进兼容性**：已发布字段编号永不复用、不改类型；废弃字段使用 `reserved` 保留；破坏性变更升级主版本目录（`v1` → `v2`）。

### 4.2 统一错误模型与语义分层（`pkg/errorsx`）

- **跨层统一错误载体**：Go 侧业务与存储层统一返回 `*errorsx.ErrorX`（携带 HTTP 状态码、稳定机器可读 `Reason`、人类可读 `Message` 与底层 `cause`），由 [pkg/httpx](file:///Users/loitder/workspace/Yuling/pkg/httpx/response.go) 和 [pkg/grpcx](file:///Users/loitder/workspace/Yuling/pkg/grpcx/interceptor.go) 自动映射：
  - HTTP 侧自动屏蔽未分类 5xx 内部细节；
  - gRPC 侧通过 `google.rpc.ErrorInfo` 透传 `Reason`，跨进程无损还原。
- **业务探针结果与传输错误分离**：例如 `RunDoctor` / `RunHostProbe` 在宿主机能力不满足时仍返回 `OK` 状态的完整报告（由调用方通过 `nodeclient.IsDoctorHealthy` 判定健康状态并映射北向 HTTP 503 或 CLI 退出码 `2`），仅在 RPC 本身异常时返回错误状态。

### 4.3 模块职责边界

| 目录 / 模块 | 允许放什么 | 严禁放什么 |
| :--- | :--- | :--- |
| `api/proto/` & `api/gen/go/` | 纯 Wire 契约定义与全自动生成代码 | 手写业务逻辑、CLI 格式化方法 |
| `crates/yl-shim-api/` | 纯生成的 Rust `ttrpc` 绑定 | 任何运行时逻辑或宿主机系统调用 |
| `crates/yl-shim/src/probe.rs` | 纯 Rust 宿主机领域模型与五项内核探针 | `ttrpc` / `containerd-shim` 传输细节 |
| `crates/yl-shim/src/ext_api.rs` | `ShimExtService` `ttrpc` 实现、领域到 Proto 的 `From` 转换与 UDS 生命周期 | 复杂内核探针实现 |
| `internal/nodeclient/` | `ylet` gRPC 客户端、端点安全解析（`unix://`/`grpc://`）、`IsDoctorHealthy` / `CheckStatusBadge` 公共语义 | HTTP 路由或终端打印 |
| `internal/shimclient/` | `yl-shim` `ttrpc` over UDS 客户端与端点解析 | 业务调度逻辑 |
| `internal/ylmaster/handler/{http,grpc}/` | 北向 HTTP View DTO（`NodeStatus`/`HealthStatus`）、路由、`ClusterService` 适配 | 直接触碰 `store` 或手写监听循环 |
| `internal/ylctl/cmd/` | CLI 子命令、终端渲染、`--json`（`protojson` 输出）与退出码映射 | 重复定义协议结构体 |

### 4.4 幂等性、节点租约安全与追踪规范

1. **变更类 RPC 强制幂等（`request_id`）**：`CreateSandbox`、`CreateSnapshot`、`ForkSandbox`、`AttachVolume` 等写操作请求体必须携带客户端生成的 `request_id`，支持超时安全重试。
2. **节点自注册与 `NodeRestriction` 安全边界**：由 `ylet` 主动经 `ClusterService` 注册并续约租约；M4 启用 mTLS 后，`ClusterService` 强制校验客户端证书身份与 `node_id` 匹配。
3. **编译期能力声明（Zero-Probe Create Path）**：`containerd-shim-yuling-v2 --print-capabilities` 输出静态 JSON 能力清单，供 `ylet` 与调度器在创建热路径零探测判断特性兼容性。
4. **全链路 OTel 追踪透传**：HTTP Header、gRPC Metadata 与 `ttrpc` Metadata 统一透传 `x-request-id` 与 W3C `traceparent`。

---

## 五、M0.5–M4 API 演进蓝图（四个正交 Protobuf 接口面）

```text
api/
├── proto/yuling/
│   ├── master/v1/
│   │   ├── cluster.proto   # [M0.5 已落地]  ClusterService: RegisterNode, Heartbeat, DeregisterNode
│   │   └── master.proto    # [按需拆 yl-api] 内部控制面 gRPC（前期进程内 Go biz.IBiz 直调）
│   ├── node/v1/            # [集群标准 gRPC] yl-master (Go) <-> ylet (Go)
│   │   ├── node.proto      #   [M0.5 已落地]  NodeService: GetNodeInfo, RunDoctor
│   │   ├── sandbox.proto   #   [M1 规划]      SandboxService: Create/Get/List/Delete, Exec(Stream), AttachPty(BiDi)
│   │   └── snapshot.proto  #   [M2 规划]      SnapshotService: Pause, Resume, CreateSnapshot, Fork, Rollback
│   ├── shim/v1/            # [节点内 ttrpc]  ylet (Go) <-> yl-shim (Rust) —— 唯一 Go/Rust 跨语言契约
│   │   └── shim_ext.proto  #   [M0.5 已落地]  ShimExtService: GetShimInfo, RunHostProbe (M1+ 演进至每沙箱 Snapshot/Fork/Rollback/Hotplug/DataStream)
│   └── plugin/v1/          # [M4 外置 gRPC]
│       ├── scheduler.proto #   [M4 规划]      SchedulerPlugin: Filter, Score
│       └── volume.proto    #   [M4 规划]      VolumePlugin: Mount, Unmount, Presign
└── openapi/
    └── e2b-v1.yaml         # [M3 规划]      北向对外 E2B 兼容 REST 契约真源
```

---

## 六、标准开发与 CI 工作流

每次新增或变更 `.proto` 契约时，遵循统一的 4 步闭环：

```bash
# 1. 编辑唯一真源
vim api/proto/yuling/node/v1/node.proto

# 2. 执行 Buf 规范检查并重新生成 Go 桩代码（Rust yl-shim-api 由 build.rs 自动编译）
make proto

# 3. 执行全量双栈门禁（buf lint + 生成代码一致性 diff + Go vet/race + Rust fmt/三目标 clippy/test）
make check

# 4. 交叉编译双架构静态二进制并在 Lima KVM 环境端到端冒烟验证
make build-all
make lima-smoke
```
