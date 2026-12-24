# Yuling（御灵）

面向 AI Agent（Coding、Computer-Use 与 Agentic RL Rollout）的高性能硬件级隔离 MicroVM 沙箱底座。

采用 **「Go 控制面/网关 + Rust 节点引擎与客体守护进程」** 分层架构：
* **Go 控制面与网关（`yl-master` + `ylctl` CLI）**：负责北向 **E2B 兼容 API**、原生 **MCP (`/mcp`)** 端点、OCI 容器镜像拉取编排、L7 端口预览唤醒代理（Wake-on-Access）、TLS MITM 凭证代注网关以及多节点缓存亲和调度。
* **Rust 节点运行时（`ylet`）**：常驻 Linux/KVM 计算节点，负责 Firecracker API Socket 管控、`pidfd` 进程生命周期、**XFS `ioctl(FICLONE)` (`reflink=1`)** `O(1)` 零拷贝存储、**`userfaultfd`** 无 GC 抖动缺页恢复、每实例独立 `netns` 同 IP 网络与 `virtio-vsock` 流桥接。
* **Rust 客体守护进程（`yl-agent`）**：静态编译 `musl` PID 1（体积仅 `~520 KiB`，常驻内存 `<2 MiB`），零后台 GC 脏页开销，提供多路流式命令执行、子 cgroup 进程树清理、PTY、文件操作及快照恢复后的时钟/随机源重置。

详细架构设计与调研请阅读：
* [Yuling 总体架构设计与工程路线图](docs/architecture.md)
* [Yuling 跨语言 API 契约治理与协议分层设计（ADR-002）](docs/api-design.md)
* [Agent Sandbox 深度技术调研报告（2025–2026）](docs/agent-sandbox-research.md)

---

## Monorepo 目录结构

```text
Yuling/
├── go.mod                      # Go 模块定义 (控制面、网关与北向 CLI)
├── Cargo.toml                  # Rust Workspace 定义 (节点引擎、vsock 协议与 Guest PID 1)
├── Makefile                    # Go + Rust 双栈测试、双架构静态交叉编译与 Lima 联调入口
├── api/
│   ├── buf.yaml / buf.gen.yaml # Buf v2 lint 与 Go 代码生成配置
│   ├── proto/yuling/node/v1/   # Go 控制面 <-> Rust ylet 的 Node API v1 单一真源 (.proto)
│   └── gen/go/                 # `make proto` 自动生成的 Go Protobuf/gRPC 代码
├── pkg/
│   ├── app/                    # 基于 Cobra 的通用守护进程应用骨架（参考 onexstack/onex）
│   └── version/                # 统一构建版本元信息（支持 -ldflags 注入）
├── internal/
│   ├── nodeclient/             # 支持 Unix Socket (单机) 与 TCP/gRPC (集群) 的 ylet 客户端
│   ├── controlplane/           # yl-master 控制面服务与北向 HTTP 路由
│   └── ylctl/cmd/              # ylctl 的模块化 Cobra 子命令树 (status/doctor/version/util)
├── cmd/
│   ├── yl-master/              # Go 北向控制面守护进程 (main.go -> app/{server.go,options/})
│   └── ylctl/                  # Go 开发者与运维命令行客户端入口 (调用 internal/ylctl/cmd)
├── crates/
│   ├── yl-node-api/            # 基于 protox + tonic-prost-build 从 api/proto 直接生成的 Rust gRPC 契约
│   ├── yl-proto/               # Rust ylet <-> yl-agent 共享的 vsock 有界帧协议
│   ├── yl-agent/               # Guest MicroVM 内部静态编译的 PID 1 守护进程
│   └── ylet/                   # Linux/KVM 计算节点引擎 (含 doctor 探针与 tonic gRPC Node API 服务)
├── docs/
│   ├── architecture.md         # Yuling 架构设计、ADR 与里程碑蓝图
│   └── agent-sandbox-research.md
└── hack/
    └── lima/
        ├── yuling-dev.yaml     # Ubuntu 24.04 ARM64 嵌套 KVM + 40GiB XFS reflink=1 测试虚拟机
        └── install.sh          # 一键将 Go + Rust 四个静态二进制投递安装至测试 VM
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
make proto          # 执行 buf lint 并从 api/proto 重新生成 Go Protobuf/gRPC 桩代码
make check          # 运行 proto-check + Go (gofmt/vet/test) + Rust (fmt/clippy 三目标/test) 全量检查
make build          # 交叉编译 ARM64 Linux 全套产物 (yl-master, ylctl, ylet, yl-agent)
make build-x86_64   # 交叉编译 x86_64 Linux 全套产物
make build-all      # 同时构建 ARM64 与 x86_64 双架构全部四个静态二进制
```

编译产物统一汇聚在 `dist/linux-arm64/` 与 `dist/linux-amd64/` 下，便于直接打包分发。

### 3. 在 Lima 测试底座验证 Go ↔ Rust 跨层联调

```bash
# 1. 创建/启动带嵌套 KVM 与 40GiB XFS (reflink=1) 数据卷的 yuling-dev 测试机
make lima-up

# 2. 本地交叉编译并将 Go + Rust 四个二进制安装至 yuling-dev:/usr/local/bin
make lima-install

# 3. 验证节点内核探针 + 启动 ylet 与 yl-master 完成 Go <-> Rust 端到端健康联调
make lima-doctor
make lima-smoke
```
