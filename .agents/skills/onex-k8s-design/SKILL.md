---
name: onex-k8s-design
description: >-
  基于 onexstack/onex 与 Kubernetes 生产级架构实践编写地道、健壮且易于维护的 Go 代码。
  每当编写、评审、重构、调试或设计 Go 代码时使用本技能，包括新服务、命令行工具（CLI）、
  包结构划分、接口设计、pkg/options 通用子选项、pkg/server 通用传输层服务、pkg/app 隔离 Viper 配置体系、
  cmd/<svc>/app 组合与 internal/<svc> (Config.NewServer -> Server.Run) 装配、错误处理、并发控制、
  HTTP/gRPC 服务端/客户端、go.mod 或单元测试。只要涉及 Go、golang、.go 文件、go.mod、Cobra CLI、
  Viper、YAML 配置、goroutine、channel 或 Go 项目目录结构即可触发，即使未显式要求“最佳实践”。
---

# Go 编码与 `onex` / Kubernetes 工程设计实践

提炼自 Effective Go、Google Go Style Guide、Uber Go Style Guide 与 `onexstack/onex` / `kubectl` 工程实践。本文件仅作为核心红线与路由总纲，各专题唯一权威规范位于 `references/` 目录。

## 1. 专题参考路由（按需阅读，单点维护）

- **[references/server-and-config.md](./references/server-and-config.md)**：**常驻守护进程与配置全链路规范**（`pkg/options.IOptions` + `pkg/server` + `pkg/app` 隔离 Viper + `cmd/<svc>` + `internal/<svc>` 装配、三端 1:1 点分命名、动静配置分离与新增配置 Checklist）。
- **[references/cli-subcommands.md](./references/cli-subcommands.md)**：**多子命令客户端 CLI 规范**（`ylctl` 叶子命令单文件闭环、`cobra.Group`、`IOStreams`、`ExitError` 退出码收敛、`Factory` 演进时机）。
- **[references/concurrency-and-errors.md](./references/concurrency-and-errors.md)**：**并发、HTTP/UDS 加固与错误处理**（Goroutine 生命周期、`pkg/server` 优雅停机、HTTP 客户端防慢速/防超大响应体、错误分级与 `errors.Join`）。
- **[references/testing-practices.md](./references/testing-practices.md)**：**前沿 Go 1.24–1.26 高信号测试实践**（`testing/synctest`、`t.Context()`、`b.Loop()`、`testing.F` Fuzzing、`configs/*.yaml` 防漂移测试与反水测试红线）。

## 2. 项目目录布局与职责边界

```text
<repo>/
├── api/                       # 对外/跨层契约定义（Protobuf/OpenAPI）与自动生成代码
├── configs/                   # 各守护进程 YAML 配置示例模板（与 ServerOptions 1:1 对齐，单测防漂移）
├── pkg/                       # 低耦合、可跨服务复用的基础框架层（对齐 onexstack/pkg）
│   ├── app/                   # Cobra 应用启动骨架（NamedFlagSets、唯一隔离 Viper 加载、信号上下文）
│   ├── errorsx/               # 统一跨协议结构化错误模型（HTTP 状态码 <-> gRPC status 双向映射）
│   ├── grpcx/                 # 通用 gRPC Unary/Stream 拦截器链（Recovery、RequestID、slog、ErrorMapper）
│   ├── httpx/                 # 控制面 Gin 轻封装（Release 模式、slog 中间件链、统一响应与 BindJSON）
│   ├── options/               # 通用基础设施子选项（照抄 onexstack：IOptions、InsecureServingOptions、GRPCOptions）
│   ├── server/                # 通用 HTTP / gRPC 传输层服务（Run/GracefulStop/Listen 与 Serve 编排）
│   └── version/               # 支持 -ldflags 注入的构建版本信息
├── internal/                  # 本仓库私有业务实现与服务组装（零 viper 依赖）
│   ├── <daemon>/              # 对齐 onex 三层架构：server.go 装配 handler -> biz -> store/runtime
│   │   ├── server.go          # Config.NewServer() -> Server.Run(ctx)，装配三层与 pkg/server
│   │   ├── handler/{http,grpc}/ # 传输层：仅做协议解析、入参校验与响应映射，只依赖 biz.IBiz
│   │   ├── biz/               # 业务逻辑层：IBiz 聚合接口 + 按领域拆分的子包（如 biz/node/）
│   │   ├── store/ (或 runtime/) # 存储/驱动层：IStore 工厂接口 + 可插拔实现（如 store/memory/、store/redis/）
│   │   └── model/             # 纯领域实体模型（无传输与存储驱动依赖，供各层共享防循环导入）
│   ├── <client>/              # 跨组件复用客户端（如 nodeclient、shimclient）
│   └── <cli>/cmd/             # 模块化多子命令 Cobra CLI 树（如 ylctl）
└── cmd/                       # 极薄二进制入口（仅 CLI 绑定与三步启动，严禁堆放业务与监听编排）
    ├── <daemon>/              # main.go -> app/{server.go, options/options.go}
    └── <cli>/                 # main.go -> internal/<cli>/cmd
```

### 核心架构不变量

- **严格克制依赖与抽象**：标准库优先（`net/http`、`errors.Join`、`log/slog`、`os/signal`、`testing`）；避免造 `util`/`common`/`helpers` 等杂物包，包名必须表达提供的具体能力。
- **控制面与数据面框架边界**：控制面 HTTP（`yl-master`）使用 `Gin` + `pkg/httpx` + `pkg/errorsx`（流式端点如 `/mcp` 通过 `gin.WrapH` 挂载标准 `http.Handler`）；内部 gRPC 统一挂载 `pkg/grpcx.DefaultServerOptions()`；高频数据面（`yl-proxy`、`yl-egress`）与 CLI/节点代理（`ylet`、`ylctl`）严禁引入 `Gin`，保持原生 `net/http` 与轻量二进制体积。
- **全仓唯一 `viper` 入口**：仅 `pkg/app/config.go` 允许引入 `viper`（每次执行独立 `viper.New()` + `BindPFlag` + `UnmarshalExact`），严禁使用全局 `viper` 单例。
- **直接复用 `pkg/options` + `pkg/server`，拒绝套娃**：
  - 子系统选项实现 `options.IOptions`（`AddFlags(fs, fullPrefix)` + `Validate() []error`），根 `ServerOptions` 实现 `app.NamedFlagSetOptions`；
  - `ServerOptions.Config()` **直接将 `*options.InsecureServingOptions` / `*options.GRPCOptions` 指针传入 `internal/<svc>.Config`**，禁止逐字段复制搬运，也不搞多余的 `CompletedConfig` 私嵌套娃；
  - HTTP / gRPC 监听、Unix Socket 清理与优雅关停统一由 `pkg/server` 托管，业务包只实现纯粹的 `http.Handler` 或 gRPC Service。

## 3. 代码风格与类型/错误速查

- **接口定义在消费端**，保持短小（1～3 个方法），并用 `var _ Iface = (*Impl)(nil)` 做编译期断言；接收接口，返回具体结构体。
- **避免命名口吃**（用 `nodeclient.New` 而非 `nodeclient.NewNodeClient`）；消除包级可变全局状态与带副作用的 `init()`。
- **错误处理**：用 `fmt.Errorf("action %q: %w", id, err)` 补充边界上下文；用 `errors.Is` / `errors.As` 判错（严禁 `strings.Contains(err.Error(), ...)`）；多参数校验用 `errors.Join` 一次性暴露全部错误；错误只处理一次（要么返回，要么在顶层记录）。
- **并发与 HTTP 安全**：`ctx context.Context` 永远作为首参且绝不存入 struct；每个 goroutine 必须有明确退出条件；`http.Server` 必须设 `ReadHeaderTimeout`（流式端点如 `/mcp` 不设短 `WriteTimeout`）；`http.Client` 禁掉 `http.DefaultClient`，显式设 `Timeout` 并用 `io.LimitReader` 限制响应体读取上限。
- **高信号测试**：只测状态机/并发/租约、协议与安全解析边界、真实 Bug 回归及关键本地传输契约（配合 `configs/<svc>.yaml` 防漂移单测）；严禁写测 Flag 解析、`--help` 文案、常量或 Fake 原样透传的水测试。

## 4. 交付前必跑检查

```bash
gofmt -l cmd internal pkg  # 必须无输出（或执行 gofmt -w cmd internal pkg）
go vet ./...
go test -race ./...
go mod tidy                # go.mod / go.sum 有变动时执行
```

若仓库含 `Makefile` 目标（`make check`、`make build-all`、`make lima-smoke`），按仓库 `AGENTS.md` 门禁执行验证。
