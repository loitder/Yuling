# Yuling 跨语言 API 契约治理与协议分层设计（ADR-002）

> **状态**：已采纳并落地（M0 基线）  
> **关联文档**：[Yuling 总体架构设计与工程路线图](architecture.md) · [Agent Sandbox 深度技术调研报告](agent-sandbox-research.md)  
> **核心结论**：Yuling 采用 **「北向 OpenAPI + 集群级标准 gRPC + 节点内每沙箱 `ttrpc` + 客体同构 `vsock` 帧」** 的分层协议体系。所有内部 RPC 以 `api/proto/` 为**单一事实来源（SSOT）**，Go 侧通过 `buf` 自动生成、Rust 侧通过纯 Rust `protox` 编译期生成，彻底消除双写漂移与本机 `protoc` 环境依赖。
>
> > [!NOTE]
> > **协议边界演进说明（M0 → M0.5）**：当前 M0 基线由 `api/proto/yuling/node/v1/node.proto`（标准 gRPC）验证了 Go ↔ Rust 零 `protoc` 闭环；随着 [architecture.md](architecture.md) 确立 **「Go `ylet` → `containerd` → Rust `yl-shim`」** 终态边界，M0.5 将把协议按运行特征精准拆分：
> > - **集群节点层**（Go `yl-master` ↔ Go `ylet`）与**外部插件层**（`SchedulerPlugin`/`VolumePlugin`）：继续走 **标准 gRPC**；
> > - **节点内运行时层**（Go `ylet` ↔ Rust `yl-shim`，真正的 Go/Rust 跨语言边界）：统一收敛至 **`ttrpc` over UDS**（与 `containerd-shim-v2` 共用同一套轻量 RPC 栈，让每沙箱 `yl-shim` 摆脱 `tonic`/`hyper`/`h2` 开销，RSS 压至 `<3 MiB`）。

---

## 一、背景与问题定义

在 Yuling 的「Go 控制面 + Rust 节点运行时 + Rust Guest PID 1」分层架构中，早期 M0 原型曾采用手写 JSON 结构体 + 手搓 HTTP/1.1 over UDS 的最小实现，迅速暴露出三类工程瓶颈：

1. **双写漂移（Double Definition Drift）**：同一组 Wire 数据结构在 Go 侧（`api/nodev1/types.go`）和 Rust 侧（`ylet/src/node_api.rs`、`probe.rs`）各自手写一遍，缺乏编译期约束，极易出现字段名、类型或命名漂移（例如 Go `ApiError` vs Rust `ApiErrorBody`）。
2. **协议契约与业务/展示逻辑耦合**：旧 `api/nodev1` 包内同时混杂了序列化结构体、默认 Socket 路径常量与 CLI 终端展示方法（`Badge()`），导致北向 HTTP JSON 视图与南向节点 Wire 协议强绑定。
3. **传输能力无法覆盖 M1+ 流式负载**：手写短连接 HTTP/1.1 无法原生承载 M1 即将引入的 `Exec` 实时 stdout/stderr 流、交互式 `PTY` 双向流以及大文件分片流式传输。

### 行业标杆对照

同赛道采用多语言架构的 MicroVM 沙箱系统普遍采用**「内外分离、双 IDL 单源」**范式：

| 参考项目 | 跨语言栈 | 对外北向 API | 对内跨语言 RPC |
| :--- | :--- | :--- | :--- |
| **CubeSandbox** (`TencentCloud/CubeSandbox`) | Go (`CubeMaster`/`Cubelet`) + Rust (`CubeAPI`/`CubeShim`) | 根目录 `openapi.yml`（E2B 兼容 REST） | `pkgs/proto/`（gRPC）+ `CubeShim/protoc/protos/`（`ttrpc` over UDS） |
| **E2B** (`e2b-dev/infra`) | Go / TS / Python | `spec/openapi.yml` | `.proto` + ConnectRPC / gRPC（`buf` 统一生成） |
| **Yuling（本文方案）** | Go (`yl-master`/`ylctl`) + Rust (`ylet`/`yl-agent`) | 北向 HTTP/JSON（M1 演进至 `api/openapi/`） | **`api/proto/` + 标准 gRPC（`grpc-go` + `tonic`）**；客体层保留 Rust 共享 `yl-proto` |

---

## 二、总体三层协议与 IDL 分层架构

Yuling 按**调用边界的语言异构性、传输特征与二进制体积约束**，将全链路通信划分为三个职责清晰的层级：

```mermaid
flowchart LR
    subgraph External["外部客户端与 AI Agent"]
        SDK["E2B SDK / HTTP Client / MCP Client"]
        CLI["ylctl CLI (Go)"]
    end

    subgraph Northbound["Tier 0: 北向控制面 API (Go yl-master)"]
        GW["HTTP / E2B REST / Streamable MCP\n(显式 Go View DTO, M1 引入 OpenAPI)"]
    end

    subgraph Southbound["Tier 1: 南向节点契约 Node API v1 (SSOT: api/proto/)"]
        PROTO["api/proto/yuling/node/v1/*.proto"]
        GO_GEN["Go: buf -> api/gen/go/ (grpc-go)"]
        RS_GEN["Rust: protox + tonic-prost-build -> yl-node-api"]
        PROTO -.-> GO_GEN
        PROTO -.-> RS_GEN
    end

    subgraph Node["计算节点运行时 (Rust ylet)"]
        YLET["ylet (tonic gRPC Server\nUDS / mTLS HTTP2)"]
    end

    subgraph Guest["MicroVM 客体层 (Rust yl-agent)"]
        AGENT["yl-agent (PID 1, ~517 KiB musl\n无 tokio/tonic 依赖)"]
    end

    SDK -->|"HTTP/JSON / SSE / WS"| GW
    CLI -->|"HTTP/JSON (/healthz)"| GW
    GW <-->|"gRPC over UDS (单机) / mTLS HTTP2 (集群)"| YLET
    CLI -.->|"直连诊断 gRPC over UDS/TCP"| YLET
    YLET <-->|"Tier 2: virtio-vsock 有界帧 (共享 crates/yl-proto)"| AGENT
```

### 各层级技术选型准则

| 层级 | 通信双方 | 协议与 IDL | 核心选型理由 |
| :--- | :--- | :--- | :--- |
| **Tier 0（北向对外）** | 外部 SDK / Agent / `ylctl` → `yl-master` (Go) | HTTP/JSON + SSE/WS（M1 引入 `api/openapi/`） | 面向生态兼容（E2B REST 与 MCP），北向 JSON 视图在 `internal/controlplane` 显式建模，与内部 gRPC Wire 解耦 |
| **Tier 1（南向节点）** | `yl-master` / `ylctl` (Go) ↔ `ylet` (Rust) | **Protobuf (`proto3`) + gRPC（`grpc-go` + `tonic`）** | 唯一跨语言边界；原生支持 UDS 与 mTLS HTTP/2、Server/BiDi Streaming（`Exec`/`PTY`）以及强类型编译期契约 |
| **Tier 2（客体带外）** | `ylet` (Rust) ↔ `yl-agent` (Rust) | **共享 crate `crates/yl-proto` + `virtio-vsock` 4B-BE 有界帧** | 两端同构 Rust，天然共享同一套类型无双写问题；避免把 `tokio`/`tonic`/HTTP2 引入 Guest PID 1，守住 `~517 KiB` 静态体积与 `<2 MiB` 常驻内存 |

### 为什么 Tier 1 选择标准 gRPC，而非 ConnectRPC 或 OpenAPI？

| 候选方案 | 双向流 (`Exec`/`PTY`) | Go + Rust 生态对称度 | 静态 musl 交叉编译 | 结论 |
| :--- | :--- | :--- | :--- | :--- |
| **标准 gRPC（`grpc-go` + `tonic`）** | 原生支持 | **极佳**（双方均为工业界一等公民） | 纯 Rust + `rustls` 无 OpenSSL 依赖，完美支持 `cargo-zigbuild` | **采纳** |
| **ConnectRPC** | 支持（但 Rust 侧仍需走 `tonic`） | 不对称（无成熟官方 Rust 服务端，回落到标准 gRPC 协议） | 同上 | 不采纳（引入额外抽象无收益） |
| **OpenAPI 3.1 代码生成** | 差（流式/PTY 需另造 WS/SSE 协议） | 一般（生成代码冗长、流式类型弱） | 良好 | 仅用于北向对外 REST，不用于南向 |
| **单边定义 + JSON Schema 校验** | 无传输层约束 | 仍需维护双份结构体 | 良好 | 治标不治本，淘汰 |

---

## 三、单一事实来源（SSOT）目录布局与零 `protoc` 工具链

### 3.1 仓库目录布局

```text
api/
├── README.md                          # 契约目录规范说明
├── buf.yaml                           # Buf v2 lint (STANDARD) 与 breaking (FILE) 配置
├── buf.gen.yaml                       # Buf v2 Go 代码生成配置 (managed mode)
├── proto/
│   └── yuling/node/v1/
│       └── node.proto                 # 【唯一真源】Node API v1 服务与消息定义
└── gen/
    └── go/
        └── yuling/node/v1/
            ├── node.pb.go             # 自动生成，禁止手改
            └── node_grpc.pb.go        # 自动生成，禁止手改

crates/
└── yl-node-api/                       # 纯 Rust 契约 crate（零手写业务类型）
    ├── Cargo.toml                     # 依赖 prost / tonic / tonic-prost; build-dep: protox / tonic-prost-build
    ├── build.rs                       # 直接编译 ../../api/proto/yuling/node/v1/node.proto
    └── src/lib.rs                     # 导出 yl_node_api::v1 (tonic::include_proto!)
```

### 3.2 零全局 `protoc` 依赖的双栈构建机制

开发者与 CI 机器只需安装标准 Go 和 Rust 工具链，**不需要额外安装系统级 `protoc` 或全局 `buf`**：

1. **Go 侧（`buf` 内置纯 Go 编译器 + 固定版本工具缓存）**
   - `Makefile` 将固定版本的 `buf`、`protoc-gen-go`、`protoc-gen-go-grpc` 安装到被 `.gitignore` 忽略的 `.tools/bin/` 目录：
     - 不污染项目主 `go.mod` / `go.sum`（保持主模块依赖极简）；
     - 所有开发者和 CI 使用完全一致的生成器版本，杜绝生成 Diff 抖动。
   - `make proto` 自动执行 `buf lint` + `buf generate --clean`；
   - `make proto-check`（已集成进 `make check`）将生成结果输出至临时目录并与 `api/gen/go/` 做 `diff -ru`，**任何改了 `.proto` 却忘记重新生成的提交都会在本地与 CI 立即失败**。

2. **Rust 侧（`protox` 纯 Rust 编译器 + `build.rs` 自动触发）**
   - `crates/yl-node-api/build.rs` 通过 `cargo:rerun-if-changed` 监听 `api/proto/` 目录与 `.proto` 文件；
   - 使用 `protox::compile(...)` 在纯 Rust 中解析生成 `FileDescriptorSet`，直接交给 `tonic_prost_build::configure().compile_fds(fds)` 输出至 `OUT_DIR`；
   - `cargo check` / `cargo clippy` / `cargo test` / `cargo-zigbuild` 均自动感知 `.proto` 变更，无需单独维护 Rust 侧生成文件提交。

---

## 四、契约设计规范与边界解耦原则

### 4.1 Protobuf 契约编写规范

所有 `.proto` 文件均受 `api/buf.yaml` 的 `STANDARD` lint 与 `FILE` breaking 规则强约束：

1. **包与路径严格镜像**：文件位于 `api/proto/yuling/<domain>/v1/<name>.proto`，声明 `package yuling.<domain>.v1;`，由 `buf.gen.yaml` 的 `managed` 模式统一映射至 `github.com/loitder/yuling/api/gen/go/yuling/<domain>/v1`。
2. **每个 RPC 使用独立 Request / Response 包装消息**：即使当前入参为空（如 `GetNodeInfoRequest {}`），也必须独立建消息，禁止复用 `google.protobuf.Empty` 或跨 RPC 共享请求体，确保未来加字段 100% 向后兼容。
3. **枚举规范**：必须包含零值哨兵 `<ENUM_NAME>_UNSPECIFIED = 0`，所有枚举值带 `<ENUM_NAME>_` 前缀（例如 `CHECK_STATUS_UNSPECIFIED`、`CHECK_STATUS_PASS`）。
4. **演进兼容性**：已发布的字段编号永不复用、不改类型；废弃字段使用 `reserved` 保留编号与名称；破坏性变更升级主版本目录（`v1` → `v2`）。

### 4.2 错误模型与语义分层

- **南向 gRPC 层**：不再定义自定义 `ApiError` 消息体，统一使用标准 gRPC `status.Status` 错误码语义：
  - `INVALID_ARGUMENT`：参数校验失败（如非法 `SandboxId`、超限资源规格）；
  - `NOT_FOUND`：沙箱、模板或快照不存在；
  - `FAILED_PRECONDITION`：状态机不满足前置条件（如对非运行态沙箱执行 `Pause`）；
  - `RESOURCE_EXHAUSTED`：节点容量、XFS 空间或活跃沙箱数达到上限；
  - `UNAVAILABLE` / `DEADLINE_EXCEEDED`：节点不可达或超时；
  - `INTERNAL`：宿主机内核/VMM 内部异常。
- **业务探针结果与传输错误分离**：例如 `RunDoctor` 在宿主机某些能力不满足时仍返回 `OK` 状态的完整 `DoctorReport`（由调用方依据 `CheckItem.status` 判定健康状态并决定北向 HTTP 503 或 CLI 退出码 `2`），仅在 RPC 执行本身失败时返回 gRPC 错误。
- **北向 HTTP 网关层**：`internal/controlplane` 负责将 gRPC `status.Code` 与领域错误映射为稳定的北向 HTTP 状态码与 `controlplane.APIError` JSON 响应。

### 4.3 模块职责边界

| 目录 / 模块 | 允许放什么 | 严禁放什么 |
| :--- | :--- | :--- |
| `api/proto/` & `api/gen/go/` | 纯 Wire 契约定义与全自动生成代码 | 手写业务逻辑、默认路径常量、CLI 格式化方法 |
| `crates/yl-node-api/` | 纯生成的 Rust Protobuf/Tonic 绑定 | 任何运行时逻辑或宿主机系统调用 |
| `crates/ylet/src/probe.rs` | 纯 Rust 宿主机领域模型（`PathBuf`、枚举、探测逻辑） | gRPC/Tonic 传输细节 |
| `crates/ylet/src/node_api.rs` | `NodeService` gRPC 实现、领域模型到 Protobuf 的 `From` 转换、UDS/优雅停机 | 复杂内核探针实现 |
| `internal/nodeclient/` | gRPC 客户端封装、端点解析（`unix://` / `grpc://`）、默认 Socket 常量、连接 `Close()` 与通用健康判定 | HTTP 网关路由或终端打印 |
| `internal/controlplane/` | 北向 HTTP 路由、北向 JSON 视图 DTO（如 `NodeStatus`/`HealthStatus`/`APIError`）、消费端 `NodeBackend` 接口 | 直接耦合 gRPC 传输细节 |
| `internal/ylctl/cmd/` | CLI 子命令、终端渲染（如 `checkStatusBadge`）、`--json`（`protojson` 输出）与退出码映射 | 重复定义协议结构体 |

### 4.4 传输层、并发与生命周期加固

- **单机与集群统一抽象**：
  - 单机默认通过 `unix:///var/lib/yuling/run/ylet.sock` 通信（Socket 权限 `0660`，绑定前校验非 Socket 文件防误删，退出时由 Drop Guard 清理）；
  - 多机集群通过 `grpc://host:port`（M4 启用 mTLS）通信，`internal/nodeclient` 与 `ylet` 业务层零改动。
- **Rust 异步运行时隔离**：`ylet` 中同步阻塞的 Linux `ioctl`/文件探针均通过 `tokio::task::spawn_blocking` 执行，不阻塞 Tokio 工作线程；同时监听 `SIGINT`/`SIGTERM` 执行 `serve_with_incoming_shutdown` 优雅排空。
- **Go 客户端资源回收**：使用 `grpc.NewClient` 构造连接，在 `yl-master` 退出与 `ylctl` 命令结束时显式调用 `Close()` 释放文件描述符。

---

### 4.5 幂等性、节点租约心跳与全链路追踪规范

1. **变更类 RPC 强制幂等（`request_id`）**：`CreateSandbox`、`CreateSnapshot`、`ForkSandbox`、`AttachVolume` 等写操作请求体必须携带客户端生成的 `request_id`，支持网络抖动与超时重试，防止产生孤儿 MicroVM、重复磁盘克隆或卷引用计数泄漏。
2. **节点自注册与租约心跳**：集群模式下由 `ylet` 主动向 `yl-master`（或共享 Store）注册节点元数据、能力标签与资源水位并定期续约；单机开发模式保留 `--node-endpoint` 快捷直连。
3. **E2B 双通道路由与安全令牌**：
   - 控制面（`yl-master`/`internal/apiserver`）：承接 E2B 管理接口与 `--auth-callback-url` / `YULING_API_KEY` 租户鉴权；
   - 数据面（`yl-proxy`）：承接 `<port>-<sandbox-id>.<domain>` 的 HTTP/1.1、WebSocket 与 HTTP/2（`h2c` gRPC Ingress）；对 E2B `envd`（`49983` 端口）强制校验每沙箱独立的 Access Token，并透明桥接至对应节点的 `ylet → yl-shim → virtio-vsock → yl-agent`。
4. **全链路 OTel 追踪透传**：HTTP Header、gRPC Metadata 与 `ttrpc` Metadata 统一透传 W3C `traceparent`，串通 `apiserver → master → ylet → yl-shim → yl-agent` 五跳排障链路。

---

## 五、M0.5–M4 API 演进蓝图（四个正交 Protobuf 接口面）

基于当前已落地的 `api/proto/` 与 `buf`/`protox` 工具链，按运行层级与资源域增量演进为四个正交接口面：

```text
api/
├── proto/yuling/
│   ├── master/v1/          # [M3/多集群预留] apiserver <-> master（前期进程内 Go 接口，拆出 cmd/yl-api 时直切 gRPC）
│   ├── node/v1/            # [集群标准 gRPC] yl-master (Go) <-> ylet (Go)
│   │   ├── node.proto      #   [M0 已落地]     NodeService: GetNodeInfo, RunDoctor, Register/Heartbeat
│   │   ├── sandbox.proto   #   [M1 规划]       SandboxService: Create/Get/List/Delete, Exec(Stream), AttachPty(BiDi), Files
│   │   ├── snapshot.proto  #   [M2 规划]       SnapshotService: Pause, Resume, CreateSnapshot, Fork, Rollback
│   │   └── template.proto  #   [M1/M2 规划]    TemplateService: BuildTemplate(Readiness), Alias, Evict
│   ├── shim/v1/            # [节点内 ttrpc]  ylet (Go) <-> yl-shim (Rust) —— 唯一 Go/Rust 跨语言契约
│   │   └── shim_ext.proto  #   [M0.5 规划]     ShimExtService: Snapshot, Restore/Fork, Rollback, HotplugVolume, Exec/PTY 握手
│   └── plugin/v1/          # [M4 外置 gRPC]
│       ├── scheduler.proto #   [M4 规划]       SchedulerPlugin: Filter, Score
│       └── volume.proto    #   [M4 规划]       VolumePlugin: Mount, Unmount, Presign
└── openapi/
    └── e2b-v1.yaml         # [M3 规划]       北向对外 E2B 兼容 REST 契约真源
```

> **关于 `yl-shim` 选择 `ttrpc` 的关键考量**：`containerd-shim-v2` 本身基于 `ttrpc`，`ShimExtService` 复用同一 `ttrpc` 栈可避免在每个沙箱常驻的 `yl-shim` 进程内同时加载 `ttrpc` 和 `tonic`/`hyper`/`h2` 两套 RPC 运行时；高频 `Exec`/`PTY` 字节流则通过握手后直连独立 UDS/`vsock` 流转发，避免在控制通道反复 Protobuf 拆封大块数据。

M1 `sandbox.proto` 流式接口形态示意：

```protobuf
service SandboxService {
  rpc CreateSandbox(CreateSandboxRequest) returns (CreateSandboxResponse);
  rpc DeleteSandbox(DeleteSandboxRequest) returns (DeleteSandboxResponse);

  // Server Streaming：实时透传 guest virtio-vsock stdout/stderr 与退出事件
  rpc Exec(ExecRequest) returns (stream ExecEvent);

  // Bidirectional Streaming：交互式 PTY 输入/Resize 与终端输出双向透传
  rpc AttachPty(stream AttachPtyRequest) returns (stream AttachPtyResponse);
}
```

---

## 六、标准开发与 CI 工作流

每次新增或变更南向接口时，遵循统一的 4 步闭环：

```bash
# 1. 编辑唯一真源
vim api/proto/yuling/node/v1/node.proto

# 2. 执行 Buf 规范检查并重新生成 Go 桩代码（Rust 侧由 build.rs 自动编译）
make proto

# 3. 执行全量双栈门禁（buf lint + 生成代码一致性 diff + Go vet/race + Rust fmt/三目标 clippy/test）
make check

# 4. 交叉编译双架构静态二进制并在 Lima KVM 环境端到端冒烟验证
make build-all
make lima-smoke
```
