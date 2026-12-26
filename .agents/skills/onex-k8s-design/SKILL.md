---
name: onex-k8s-design
description: >-
  基于 onexstack/onex 与 Kubernetes 生产级架构实践编写地道、健壮且易于维护的 Go 代码。
  每当编写、评审、重构、调试或设计 Go 代码时使用本技能，包括新服务、命令行工具（CLI）、
  包结构划分、接口设计、pkg/options 通用子选项、Viper YAML/环境变量配置体系、cmd/<svc>/app/options 组合与 internal/<svc> (Config -> CompletedConfig -> Server)
  装配、错误处理、并发控制、HTTP/gRPC 服务端/客户端、go.mod 或单元测试。只要涉及 Go、golang、
  .go 文件、go.mod、Cobra CLI、Viper、YAML 配置、goroutine、channel 或 Go 项目目录结构即可触发，即使未显式要求“最佳实践”。
  综合自 Effective Go、Google Go Style Guide、Uber Go Style Guide、Go Code Review Comments
  以及 onex/kubectl 生产级 CLI 与服务端架构实践。
---

# Go 编码与 `onex` / Kubernetes 工程设计实践

提炼自 Effective Go、Google Go Style Guide、Uber Go Style Guide 与 `onex`/`kubectl` 生产级工程实践。更详细的架构模板与并发/错误专题见 `references/` 目录。

## 1. 核心心智

- **写地道（Go-shaped）的代码。** 优先保证清晰度、扁平控制流、组合优于继承与小而专注的包，避免把 Java/C++/Python 的类继承层次和过度抽象照搬进 Go。
- **零值可用与显式不变量。** 结构体尽量做到零值安全；当存在必填依赖或约束时，提供 `NewX(...) (*X, error)` 构造函数，在入口一次性完成校验并补齐安全默认值。
- **区分库代码与应用代码。** 公共库（`pkg/`）保持导出面小、语义稳定、依赖极简；内部应用包（`internal/`）优先追求高内聚与可读性，不做臆测性的过度泛化。
- **保持依赖克制。** 标准库优先（`net/http`、`errors.Join`、`log/slog`、`os/signal`、`testing`），仅在确能消除大量样板代码时引入第三方库（如 `spf13/cobra`、`spf13/pflag`）。

## 2. 交付代码前必跑检查

提交或交付前执行以下检查并修复全部问题：

```bash
gofmt -l .                 # 必须无输出（或执行 gofmt -w .）
go vet ./...
go test -race ./...
go mod tidy                # 依赖有变动时执行
```

若仓库已配置 `Makefile` 检查目标（如 `make check-go`）或 `golangci-lint`，应一并运行；涉及跨平台静态构建的服务需额外验证交叉编译（如 `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./...`）。

## 3. 项目目录布局与包边界

```text
<repo>/
├── api/                       # 跨层/对外契约定义（Protobuf/OpenAPI）与自动生成代码
├── configs/                   # 各守护进程 YAML 配置示例模板（与代码选项 1:1 对齐，由单测防漂移）
├── pkg/                       # 低耦合、可复用的公共基础库
│   ├── app/                   # Cobra 应用骨架（NamedFlagSets、隔离 Viper 配置加载、信号停机）
│   ├── options/               # 跨服务复用的通用子系统 Options（HTTPOptions、GRPCOptions、RedisOptions 等）
│   └── version/               # 支持 -ldflags 注入的构建版本信息
├── internal/                  # 仅本仓库可见的私有业务实现与服务端装配（编译器强制隔离，零 viper/cobra/pflag 依赖）
│   ├── <service>/             # 服务端 Config -> CompletedConfig -> Server 装配、核心域逻辑、HTTP/gRPC 服务、调度器等
│   └── <cli>/cmd/             # 模块化 Cobra CLI 子命令树
└── cmd/                       # 极薄的二进制入口（仅 CLI 启动与选项绑定，严禁放 Config/Server 编排逻辑）
    ├── <daemon>/              # main.go -> app/{server.go, options/options.go}
    └── <cli>/                 # main.go -> internal/<cli>/cmd
```

- **保持 `main.go` 极简。** `main()` 只负责启动应用和映射进程退出码，不在 `package main` 中写参数解析、HTTP 路由或业务逻辑。
- **避免顶层杂物包**（如 `util`、`common`、`misc`、`helpers`）。包名应表达“它提供什么能力”（如 `nodeclient`、`controlplane`、`version`），而不是“它装了什么语法元素”（如 `models`、`types`）。
- **包注释规范：** 每个包的主文件顶部写一句简洁的 `// Package <name> ...` 说明职责。

## 4. CLI 与服务端双形态架构（`onex` / `kubectl` 范式）

根据二进制形态选择合适的目录与选项组织方式（完整模板见 [cli-and-app-layout.md](./references/cli-and-app-layout.md)）：

| 二进制类型 | 推荐布局 | Options 放置策略 |
| :--- | :--- | :--- |
| **常驻守护进程 / 服务端**（`cmd/<svc>/`） | `cmd/<svc>/main.go` → `cmd/<svc>/app/{server.go, options/options.go}` + `internal/<svc>/server.go`，复用 `pkg/app` + `pkg/options` | `cmd/<svc>/app/options` 按子系统组合 `pkg/options` 与专属子选项（禁止平铺、禁止定义 `Config`），直接返回 `*internal/<svc>.Config`；`Config → Complete() CompletedConfig → New()` 与 `Server.Run(ctx)` 统一收归 `internal/<svc>/`。 |
| **多子命令客户端 CLI**（`cmd/<cli>/`） | 薄 `main.go` → `internal/<cli>/cmd/{cmd.go, <subcmd>/<subcmd>.go, util/}` | **叶子命令单文件闭环：** 同一个文件内聚 `Options`、`NewOptions`、`NewCmdX`、`Complete`、`Validate`、`Run`。 |
| **多动作资源命令** | `internal/<cli>/cmd/<resource>/<resource>.go` + `<resource>_<action>.go` | 父文件只注册子命令和公共展示辅助函数；每个动作文件独立维护各自的 `Options` 与生命周期。 |

### CLI 与 Options / Config 分层核心原则（完整规范见 [config-architecture.md](./references/config-architecture.md)）

- **通用子选项放 `pkg/options/`，遵循 `onex` 点分 Flag 命名，绝不平铺。** HTTP、gRPC、Redis、TLS、Metrics 等可跨二进制复用的配置各自独立成 struct（带 `AddFlags(*pflag.FlagSet)`、`Complete()`、`Validate()` 与 `mapstructure:"..."` tag，支持 `WithHTTPPrefix` / `WithGRPCPrefix`）；命令行 Flag、YAML 路径与环境变量名三端 1:1 对齐（`kebab-case`，如 `--http.addr` ↔ `http.addr` ↔ `YL_MASTER_HTTP_ADDR`）。
- **YAML / 环境变量配置加载统一收敛在 `pkg/app/config.go`（零全局 `viper` 单例、零手搓反射）。** 全仓库只有 `pkg/app/config.go` 引入 `viper`（每次执行独立创建 `viper.New()`），`pkg/options`、`cmd/*/app/options` 与 `internal/*` 均保持零 `viper` 依赖；借助点分 Flag 与 YAML 1:1 对齐，跳过 `config`/`help`/`version` 保留 Flag 后直接通过 `v.BindPFlag` + `v.UnmarshalExact` 原生实现严格优先级 **`默认值 < YAML (-c) < 环境变量 (<PREFIX>_*) < CLI 显式 Flag`** 与拼错字段快速失败。
- **每个守护进程须维护 `configs/<svc>.yaml` 示例模板。** 模板字段与 `ServerOptions` 的 `mapstructure` tag 保持同步；若需运行期热更（配额/策略），与启动期静态配置物理分离。
- **严格区分 `cmd/<svc>/app/options` 与 `internal/<svc>` 的运行时 `Config` / `Server`。** `cmd/` 永远保持极薄：只负责 CLI/配置文件解析、归一化（`Complete`）、校验（`Validate`）以及翻译为 `*internal/<svc>.Config`（禁止在 `options` 包内复制重复的 `RuntimeConfig`，也不要把复杂的 `Config`/`Server` 并发启停编排塞进 `cmd/`）；真正的 `Config → Complete() CompletedConfig → New()`（通过私有内嵌 `*completedConfig` 做编译期防线）与 `Server.Run(ctx)` 全部放在 `internal/<svc>/`，零 `cobra`/`pflag` 依赖且便于直接单测与复用。
- **保持 `cmd/<svc>/app/server.go` 极简。** `run(opts)` 只做 3 步串联：`opts.Config()` → `cfg.Complete().New()` → `srv.Run(ctx)`。
- **使用 `RunE` 而非在子命令内部直接 `os.Exit`。** 通过类型化的 `ExitError` 向上传递特定退出码（如探针不健康返回 `2`），统一在 `main.go` 转换为进程退出码，确保每个子命令可直接单元测试。
- **注入 `IOStreams`（`In` / `Out` / `ErrOut`）。** CLI 命令不要直接读写全局 `os.Stdout`/`os.Stderr`，测试时注入内存 `bytes.Buffer` 即可无副作用断言输出。
- **3 个以上子命令共享客户端/配置时再引入 `Factory`。** 将公共参数（`--server`、`--timeout`、`--config`）上提到根命令 `PersistentFlags`，通过 `cmdutil.Factory` 在 `Complete(f)` 中按需构造客户端，避免过早抽象。

## 5. 类型、接口与 API 设计

- **接收接口，返回具体结构体。** 接口应定义在**调用方（消费端）**包中，而非实现方包中。
- **保持接口短小精悍（1～3 个方法）。** 通过组合小接口表达复杂能力（参考 `io.Reader` / `io.Closer`）。
- **编译期断言接口实现：**
  ```go
  var _ app.NamedFlagSetOptions = (*ServerOptions)(nil)
  ```
- **合理选择 Functional Options 与 `Config` 结构体。** 需要灵活扩展、大量可选钩子的框架构造函数用 `type Option func(*App)`；偏平的必填+可选依赖集合直接传 `Config` 结构体更直观。
- **值接收者 vs 指针接收者：** 若任一方法需要修改状态、结构体包含同步原语（`sync.Mutex`）或不可拷贝资源、或结构体较大，一律使用指针接收者；同一类型的接收者风格应保持一致。
- **避免命名口吃（stuttering）：** 用 `nodeclient.New(...)` 和 `nodeclient.Client`，不要写成 `nodeclient.NewNodeClient(...)`。
- **避免包级可变全局变量与带副作用的 `init()`**（如网络请求、磁盘读写、修改环境变量）。依赖全部通过构造函数显式传入。

## 6. 错误处理

- **显式处理每个错误。** 不随意用 `_` 吞掉错误（除非已确认失败完全不可恢复且无副作用，例如响应头已写出后的兜底编码）。
- **使用 `%w` 包装上下文：** `fmt.Errorf("dial ylet (%s): %w", endpoint, err)`。每一层只补充当前边界的新增上下文，避免多层叠加 `"failed to ...: failed to ..."`。
- **使用 `errors.Is` / `errors.As` 判错，** 严禁在生产逻辑中用 `strings.Contains(err.Error(), ...)` 做错误分支判断。
- **参数校验优先用 `errors.Join(errs...)` 聚合错误**（Go 1.20+），一次向用户暴露全部非法配置项，而不是修一个报一个。
- **不要用 `panic` 处理常规运行期或输入错误。** `panic` 仅用于表达不可能发生的程序内部不变量破坏。
- **错误只处理一次：** 要么打印日志，要么向上返回，不要在调用链的每一层既打日志又返回。

## 7. 并发、Context 与 HTTP 加固

完整模式见 [concurrency-and-errors.md](./references/concurrency-and-errors.md)，核心要求如下：

- **`context.Context` 永远作为第一个参数**（`ctx context.Context`），且**绝不存入结构体字段**。
- **每个 goroutine 都必须有明确的退出条件。** 禁止启动无法取消或无回收路径的孤儿 goroutine，结合 `ctx.Done()`、`sync.WaitGroup` / `errgroup` 或容量为 `1` 的缓冲错误通道（`make(chan error, 1)`）防泄漏。
- **优雅停机：** 守护进程统一通过 `signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)` 驱动生命周期，停机时使用独立超时上下文调用 `httpServer.Shutdown(shutdownCtx)`。
- **HTTP 服务端与客户端加固：**
  - `http.Server` 必须配置 `ReadHeaderTimeout`（防御慢速请求头攻击）。
  - `http.Client` 必须显式设置 `Timeout`（或结合单次请求 `context.WithTimeout`），生产代码禁止使用 `http.DefaultClient`。
  - 始终 `defer resp.Body.Close()`，并用 `io.LimitReader(resp.Body, maxBytes)` 限制响应体读取上限。

## 8. 测试实践（宁缺毋滥，严禁水测试）

### 8.1 价值准入门槛（只测真正会出 Bug 的地方）

**只写以下 4 类高价值测试：**
1. **状态机、并发与生命周期不变量**：租约过期、断联重注册、连接池 IP 漂移替换与关闭、并发锁、优雅停机与资源清理。
2. **非平凡解析、协议编解码与安全边界**：帧长度防 OOM、ID 防路径穿越、配置合并优先级（`Defaults < YAML < Env < CLI`）与 `UnmarshalExact` 拦截。
3. **真实 Bug 回归测试**：修 Bug 前先写复现用例锁死根因。
4. **少量真实跨进程/跨层集成测试**：真实 UDS gRPC/`ttrpc` 往返或端到端冒烟，而不是给每一层薄包装各 mock 一遍。

**严禁写以下 4 类低价值“水测试”：**
1. **严禁测试第三方库本身**：不测 `pflag`/`cobra`/`clap` 能否 parse 参数、不测 `--help` 文案或 `version` 输出字符串。
2. **严禁测试“构造 Fake → 透传 → 断言 Fake 原样返回”的零逻辑封装**：薄 HTTP handler 转发、薄 RPC client wrapper、纯 DTO 字段搬运不写单元测试。
3. **严禁测试常量、简单 getter、占位路由（如 501）或显而易见的单行判空**。
4. **不要追求“每个包都有 `*_test.go`”**：薄 `cmd/`、纯选项结构体 `pkg/options`、薄客户端包装允许直接无单测，由集成测试/冒烟覆盖即可。

### 8.2 编写高质量测试的技法

- **多分支逻辑优先使用表驱动测试（Table-Driven Tests）**，配合 `t.Run(tc.name, ...)` 隔离用例。
- **对外 API 优先采用黑盒测试包（`package foo_test`），** 从真实调用者视角验证导出设计与易用性。
- **测试辅助函数务必标记 `t.Helper()`，** 资源清理统一注册到 `t.Cleanup(...)`，保证失败行号精准指向调用处。
- **优先用 `httptest.NewServer`、`t.TempDir()` 与轻量手写 Fake 结构体覆盖真实协议边界，** 避免为了简单接口引入笨重的 Mock 框架。
- **始终开启 `-race` 运行测试，** 所有并发代码必须零竞态通过 `go test -race ./...`。

## 9. 延伸参考

按需阅读以下参考文档：
- [references/config-architecture.md](./references/config-architecture.md)：配置四层架构、三端 1:1 点分命名规范、`pkg/app/config.go` 隔离 Viper 实现、动静配置分离、必配门禁测试与新增配置 Checklist。
- [references/cli-and-app-layout.md](./references/cli-and-app-layout.md)：`onex`/`kubectl` 风格守护进程（`pkg/app` + `NamedFlagSets`）与模块化 CLI（`Options`/`Complete`/`Validate`/`Run`、`IOStreams`、`ExitError`、`Factory`）完整模板。
- [references/concurrency-and-errors.md](./references/concurrency-and-errors.md)：优雅停机、Goroutine 生命周期管理、HTTP/UDS 客户端加固与错误分级设计模式。
