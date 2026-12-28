# Yuling（御灵）

面向 AI Agent（Coding、Computer-Use 与 Agentic RL Rollout）的高性能硬件级隔离 MicroVM 沙箱底座。

采用 **「Go 控制面/节点编排 (`yl-master` / `ylet` / `ylctl`) → `containerd` → Rust 隔离运行时 (`yl-shim` / `yl-agent`)」** 分层架构，以 `containerd-shim-v2` + `ttrpc` 作为清晰的 Go/Rust 跨语言边界：
* **Go 控制面与节点编排（`yl-master`、`ylet`、`ylctl`）**：`yl-master` 与 `ylet` 均按 `onexstack/onex` 三层架构组织（`handler/{http,grpc}` → `biz` → `store`/`runtime` + `model`），北向 E2B REST / MCP 适配层仅依赖 `biz.IBiz` 接口；`ylet` 原生对接 `containerd` Go SDK 与 `ttrpc` 扩展通道，向控制面提供标准 gRPC `Node API v1`。
* **Rust 隔离运行时（`containerd-shim-yuling-v2` / `crates/yl-shim`）**：实现标准 `containerd-shim-v2`（`io.containerd.yuling.v2`）与轻量 `ttrpc` `ShimExtService`（零 `tonic`/`hyper`/`h2` 依赖），承载宿主机 KVM / XFS `FICLONE` / `userfaultfd` / TUN 探针及后续 `yl-vmm`、`yl-cow`、`yl-net` 无 GC 热路径。
* **Rust 客体守护进程（`yl-agent`）**：静态编译 `musl` PID 1（体积约 `~520 KiB`，常驻内存 `<2 MiB`），零后台 GC 脏页开销，通过带外 `virtio-vsock` 承载多路流式 `Exec`、PTY、文件与快照后状态重置。

详细架构设计与调研请阅读：
* [Yuling 总体架构设计与工程路线图](docs/architecture.md)
* [Yuling 跨语言 API 契约治理与协议分层设计（ADR-002）](docs/api-design.md)
* [CubeSandbox 架构深度剖析](docs/cubesandbox-architecture-research.md)
* [Agent Sandbox 深度技术调研报告（2025–2026）](docs/agent-sandbox-research.md)

---

## Monorepo 目录结构

```text
Yuling/
├── go.mod                      # Go 模块定义 (控制面、节点代理、containerd/ttrpc 客户端与 CLI)
├── Cargo.toml                  # Rust Workspace 定义 (yl-shim、ttrpc 契约、vsock 协议与 Guest PID 1)
├── Makefile                    # Go + Rust 双栈测试、双架构静态交叉编译与 Lima 联调入口
├── api/
│   ├── buf.yaml / buf.gen.yaml # Buf v2 lint 与 Go gRPC / ttrpc 双插件生成配置
│   ├── proto/yuling/master/v1/ # ylet -> yl-master 的 ClusterService 节点注册与租约心跳真源 (.proto)
│   ├── proto/yuling/node/v1/   # yl-master <-> ylet 的 Node API v1 标准 gRPC 真源 (.proto)
│   ├── proto/yuling/shim/v1/   # Go ylet <-> Rust yl-shim 的 ShimExtService ttrpc 真源 (.proto)
│   └── gen/go/                 # `make proto` 自动生成的 Go Protobuf / gRPC / ttrpc 代码
├── pkg/
│   ├── app/                    # 基于 Cobra 的通用守护进程应用骨架（隔离 Viper 配置加载）
│   ├── errorsx/                # 统一 HTTP / gRPC 结构化错误模型与双向状态码映射
│   ├── grpcx/                  # 通用 gRPC Unary/Stream 拦截器链（Recovery、RequestID、slog、ErrorMapper）
│   ├── httpx/                  # 控制面 Gin 轻封装、slog 中间件链与统一 JSON 响应/校验
│   ├── options/                # 通用基础设施子选项（IOptions、InsecureServingOptions、GRPCOptions）
│   ├── server/                 # 通用 HTTP / gRPC 传输层服务编排与优雅停机
│   └── version/                # 统一构建版本元信息（支持 -ldflags 注入）
├── internal/
│   ├── ylmaster/               # 控制面服务（onex 三层：handler/{http,grpc} -> biz -> store/memory + model）
│   ├── ylet/                   # Go 计算节点代理（handler/grpc -> biz -> runtime + registrar）
│   ├── nodeclient/             # 支持 Unix Socket (单机) 与 TCP/gRPC (集群) 的 ylet 客户端
│   ├── shimclient/             # 面向 Rust yl-shim 的 ttrpc over UDS 扩展客户端
│   └── ylctl/cmd/              # ylctl 的模块化 Cobra 子命令树 (status/doctor/version/util)
├── cmd/
│   ├── yl-master/              # Go 控制面守护进程 (main.go -> app/{server.go,options/})
│   ├── ylet/                   # Go 计算节点守护进程 (main.go -> app/{server.go,options/})
│   └── ylctl/                  # Go 开发者与运维命令行客户端入口
├── crates/
│   ├── yl-shim-api/            # 基于纯 Rust ttrpc-codegen 从 api/proto 直接生成的 ttrpc 契约
│   ├── yl-shim/                # containerd-shim-yuling-v2 (shim-v2 骨架 + ttrpc ShimExtService + 内核探针)
│   ├── yl-proto/               # Rust yl-shim <-> yl-agent 共享的 vsock 有界帧协议
│   └── yl-agent/               # Guest MicroVM 内部静态编译的 PID 1 守护进程
├── docs/
│   ├── architecture.md         # Yuling 架构设计、ADR 与 M0–M5 里程碑蓝图
│   ├── api-design.md           # 跨语言 API 契约治理与协议分层设计（ADR-002）
│   └── agent-sandbox-research.md
└── hack/
    └── lima/
        ├── yuling-dev.yaml     # Ubuntu 24.04 ARM64 嵌套 KVM + 40GiB XFS reflink=1 + containerd 测试机
        ├── install.sh          # 一键将 Go + Rust 五个静态二进制投递安装至测试 VM
        └── smoke-m0.sh         # 五跳全链路真机冒烟验证 (ylctl -> yl-master -> Go ylet -> containerd / Rust yl-shim)
```

---

## 快速开始（macOS 本地交叉编译 + Lima 嵌套 KVM 真机联调）

### 1. 前置工具

* **Go `1.24+`**（本机 `CGO_ENABLED=0` 原生交叉编译 Linux 双架构静态二进制）；
* **Rust `1.88+`** 与 [`uv`](https://docs.astral.sh/uv/)（自动拉起固定版本 `cargo-zigbuild` 与 `zig` 交叉编译 `musl` 静态二进制）：
  ```bash
  rustup target add aarch64-unknown-linux-musl x86_64-unknown-linux-musl
  ```
* **Lima `2.2.1+`**（Apple M3+ / macOS 15+，支持 `vz` 硬件嵌套虚拟化 `/dev/kvm`）。

### 2. 本地双栈检查与双架构交叉编译

```bash
make setup-hooks    # 配置本地 Git core.hooksPath=.githooks（启用提交规范与 AI 归属校验）
make proto          # 执行 buf lint 并从 api/proto 重新生成 Go Protobuf/gRPC/ttrpc 桩代码
make check          # 运行 proto-check + Go (gofmt/vet/test -race) + Rust (fmt/clippy 三目标/test) 全量检查
make build          # 交叉编译 ARM64 Linux 全套产物 (yl-master, ylet, ylctl, containerd-shim-yuling-v2, yl-agent)
make build-x86_64   # 交叉编译 x86_64 Linux 全套产物
make build-all      # 同时构建 ARM64 与 x86_64 双架构全部五个静态二进制
```

编译产物统一汇聚在 `dist/linux-arm64/` 与 `dist/linux-amd64/` 下，便于直接打包分发。

### 3. 在 Lima 测试底座验证全链路真机联调

```bash
# 1. 创建/启动带嵌套 KVM、40GiB XFS (reflink=1) 与 containerd 的 yuling-dev 测试机
make lima-up

# 2. 本地交叉编译并将 Go + Rust 五个二进制安装至 yuling-dev:/usr/local/bin
make lima-install

# 3. 验证节点内核探针 + 跑通 ylctl -> yl-master -> Go ylet -> containerd + Rust yl-shim (ttrpc) 端到端联调
make lima-doctor
make lima-smoke
```
