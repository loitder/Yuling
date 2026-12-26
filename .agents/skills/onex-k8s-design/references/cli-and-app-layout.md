# Go CLI 与服务端架构模式（`onex` / `kubectl` 风格）

本文档整理了 `github.com/onexstack/onex` 与 Kubernetes `kubectl` 中经过大规模验证的两套互补 Cobra 架构模式。

---

## 1. 常驻守护进程 / 服务端模式（`pkg/app` + `pkg/options` + 极薄 `cmd/<svc>/app` + `internal/<svc>`）

适用于长期运行的服务端进程（如 `apiserver`、`master`、`gateway`、`ylet`、`controller`、`worker`），特点是单一主入口但参数横跨多个子系统。遵循 `onexstack/onex`（如 `onex-gateway`、`onex-usercenter`）与 Kubernetes `genericoptions` + `CompletedConfig` 范式，将配置与装配划分为清晰四层，并确保 **`cmd/` 永远极薄、`Config`/`Server` 收归 `internal/<svc>/`**。

### 目录结构

```text
pkg/
├── app/
│   ├── app.go         # App 封装、函数式 Option、信号感知 Run/RunContext、-c/--config、--version、分组帮助渲染
│   ├── config.go      # 【全仓库唯一 import viper】隔离 viper.New() + BindPFlag + UnmarshalExact（零手搓反射）
│   └── options.go     # OptionsCompleter、OptionsValidator、FlagSetOptions、NamedFlagSetOptions、NamedFlagSets
└── options/           # 跨二进制复用的通用子系统 Options（按基础设施能力拆文件，点分 Flag 对齐 YAML）
    ├── http_options.go  # HTTPOptions(--http.addr 等) + WithHTTPPrefix + AddFlags/Complete/Validate
    ├── grpc_options.go  # GRPCOptions(--grpc.endpoint 等) + WithGRPCPrefix + AddFlags/Complete/Validate
    └── ...              # 按需扩展：redis_options.go、mysql_options.go、tls_options.go、metrics_options.go

cmd/<service>/         # 极薄二进制入口：只做 CLI 绑定与三步启动胶水，不放 Config/Server 实现
├── main.go            # app.NewApp().Run()
└── app/
    ├── server.go          # NewApp() + run(): opts.Config() -> cfg.Complete().New() -> srv.Run(ctx)
    └── options/
        └── options.go     # ServerOptions：组合 pkg/options + 专属子 Options，直接产出 *internal/<svc>.Config

internal/<service>/    # 服务端运行时装配与核心业务逻辑（零 cobra/pflag 依赖，可直接单测与复用）
└── server.go          # Config -> Complete() CompletedConfig -> New() -> Server.Run(ctx)
```

### 核心接口（`pkg/app/options.go`）

```go
type OptionsValidator interface {
	Validate() error
}

type OptionsCompleter interface {
	Complete() error
}

type FlagSetOptions interface {
	AddFlags(fs *pflag.FlagSet)
	OptionsValidator
}

type NamedFlagSetOptions interface {
	Flags() NamedFlagSets
	OptionsValidator
}
```

### 四层职责与代码模板

#### 第 1 层：`pkg/options/` 通用子系统选项（可跨服务复用）

每个基础设施子系统独立一个 struct，实现 `app.FlagSetOptions` 与 `app.OptionsCompleter`；字段统一打 `kebab-case` 的 `mapstructure` tag，并通过 `WithGRPCPrefix("cluster-grpc")` / `WithHTTPPrefix(...)` 支持单进程多同类端口场景，避免重复定义结构体（详细命名与加载规范见 [config-architecture.md](./config-architecture.md)）：

```go
// pkg/options/grpc_options.go
type GRPCOptions struct {
	Endpoint        string        `mapstructure:"endpoint"`
	ShutdownTimeout time.Duration `mapstructure:"shutdown-timeout"`

	prefix      string
	listenUsage string
}

var (
	_ app.FlagSetOptions   = (*GRPCOptions)(nil)
	_ app.OptionsCompleter = (*GRPCOptions)(nil)
)
```

#### 第 2 层：`cmd/<service>/app/options/options.go` 分类组合（严禁平铺、严禁定义 Config）

- 将本服务专属参数按子域拆成小结构体（如 `LeaseOptions`、`NodeOptions`、`RuntimeOptions`），与 `pkg/options` 组合进 `ServerOptions`，外层字段的 `mapstructure` tag 与子选项的点分前缀 1:1 保持一致。
- `Flags()` 将各子 Options 挂载到对应的 `NamedFlagSet`；`Complete()` 与 `Validate()` 只需 `errors.Join(...)` 逐个委托给子 Options。
- `Config() (*<svc>.Config, error)` 将原始 CLI/YAML 输入翻译为 `internal/<svc>.Config`（**严禁**在 `options` 包内再定义一个与 `ServerOptions` 字段 1:1 重复的 `RuntimeConfig`）。

```go
type ServerOptions struct {
	HTTP        *pkgoptions.HTTPOptions `mapstructure:"http"`
	ClusterGRPC *pkgoptions.GRPCOptions `mapstructure:"cluster-grpc"`
	Lease       *LeaseOptions           `mapstructure:"lease"`
}

func (o *ServerOptions) Flags() app.NamedFlagSets {
	fss := app.NewNamedFlagSets()
	o.HTTP.AddFlags(fss.FlagSet("HTTP"))
	clusterFS := fss.FlagSet("Cluster")
	o.ClusterGRPC.AddFlags(clusterFS)
	o.Lease.AddFlags(clusterFS)
	return fss
}

func (o *ServerOptions) Validate() error {
	return errors.Join(
		o.HTTP.Validate(),
		o.ClusterGRPC.Validate(),
		o.Lease.Validate(),
	)
}

func (o *ServerOptions) Config() (*ylmaster.Config, error) {
	return &ylmaster.Config{
		APIServer: apiserver.Config{
			Addr:              o.HTTP.Addr,
			ReadHeaderTimeout: o.HTTP.ReadHeaderTimeout,
			ShutdownTimeout:   o.HTTP.ShutdownTimeout,
		},
		Master: master.Config{
			HeartbeatInterval: o.Lease.HeartbeatInterval,
			NodeLeaseTTL:      o.Lease.NodeLeaseTTL,
		},
		ClusterGRPC: master.ClusterGRPCConfig{
			ListenEndpoint:  o.ClusterGRPC.Endpoint,
			ShutdownTimeout: o.ClusterGRPC.ShutdownTimeout,
		},
	}, nil
}
```

#### 第 3 层：`internal/<service>/server.go` 运行时装配与 `CompletedConfig` 类型防线

- 将 `Config`、`CompletedConfig` 与 `Server` 放在 `internal/<service>/`（而非 `cmd/` 下），确保服务端编排逻辑零 `cobra`/`pflag` 依赖，且可被包外测试或复用。
- `Config` 直接组合各内部子模块的真实 `Config`（而非零散原始字符串）。
- 通过私有内嵌 `*completedConfig` 封装 `CompletedConfig`，在编译期强制所有调用方必须先走 `cfg.Complete()` 补齐默认值，才能调用 `New()`。
- `Server.Run(ctx)` 负责协调多子服务（如 HTTP + gRPC + 后台心跳协程）的并发启动、联合取消与资源释放。

```go
// internal/ylmaster/server.go
type Config struct {
	APIServer   apiserver.Config
	Master      master.Config
	ClusterGRPC master.ClusterGRPCConfig
}

type completedConfig struct {
	*Config
}

// CompletedConfig enforces via the Go type system that Complete() was called.
type CompletedConfig struct {
	*completedConfig
}

func (c *Config) Complete() CompletedConfig {
	cfg := *c
	// 补齐各子模块零值默认配置...
	return CompletedConfig{&completedConfig{Config: &cfg}}
}

func (c CompletedConfig) New() (*Server, error) {
	// 依序装配 internal/* 子服务，失败时释放已创建资源...
}
```

#### 第 4 层：`cmd/<service>/app/server.go` 极薄入口

```go
func run(opts *options.ServerOptions) app.RunFunc {
	return func(ctx context.Context) error {
		cfg, err := opts.Config()
		if err != nil {
			return fmt.Errorf("build server config: %w", err)
		}
		srv, err := cfg.Complete().New()
		if err != nil {
			return fmt.Errorf("create server: %w", err)
		}
		return srv.Run(ctx)
	}
}
```

### 守护进程启动生命周期

1. Cobra 解析命令行参数（由 `NamedFlagSets` 按子系统分组渲染与绑定，Global 组内置 `-c/--config`、`--version`、`-h/--help`）。
2. 若传入 `--version`，直接打印 `version.Get().String(name)` 并以 `0` 退出，**不触发**配置加载、校验与服务启动。
3. 若启用了配置加载（默认开启，可用 `app.WithNoConfig()` 关闭），`pkg/app/config.go` 创建隔离的 `viper.New()`，借助点分 Flag 与 YAML 路径 1:1 对齐，直接通过 `v.BindPFlag` + `v.UnmarshalExact` 原生完成 **`默认值 < YAML 文件 (-c) < 环境变量 (<PREFIX>_*) < CLI 显式 Flag`** 合并（同时拒绝 YAML 拼写错误字段）。
4. 若实现了 `OptionsCompleter`，执行 `Complete()`（去空白、填充推导默认值、规范化路径）。
5. 若实现了 `OptionsValidator`，执行 `Validate()`（用 `errors.Join` 聚合全部校验错误）。
6. 执行 `RunFunc(ctx)`，其中 `ctx` 由 `signal.NotifyContext(..., os.Interrupt, syscall.SIGTERM)` 驱动。
7. 在 `RunFunc` 内按序完成：`opts.Config()` → `cfg.Complete().New()` → `srv.Run(ctx)`。

### 为什么坚持这套四层拆分？

- **零重复复用**：`pkg/options` 让全仓库所有守护进程共享同一套 HTTP/gRPC/DB/Redis 选项定义、Flag 命名和校验逻辑。
- **`cmd/` 保持极薄**：`cmd/<svc>/` 只留 `main.go`、`app/server.go` 和 `app/options/options.go`，所有复杂服务端装配与运行期编排收归 `internal/<svc>/`，彻底零 `cobra`/`pflag` 依赖，可直接单测。
- **编译期安全**：`CompletedConfig` 私有内嵌技巧杜绝“漏调 `Complete()` 直接构造未初始化服务”的线上隐患。

---

## 2. 多子命令客户端 CLI 模式（`cmd/<cli>/` + `internal/<cli>/cmd/`）

适用于面向开发者与运维人员的客户端命令行工具（如 `kubectl`、`onexctl`、`ylctl`）。

### 目录结构

```text
cmd/<cli>/
└── main.go                      # 薄入口：Execute() + HandleError()

internal/<cli>/cmd/
├── cmd.go                       # 根命令、cobra.Group 分组注册、全局 PersistentFlags
├── util/
│   ├── iostreams.go             # IOStreams{In, Out, ErrOut} + NewTestIOStreams()
│   ├── errors.go                # ExitError + HandleError()（无副作用保留退出码 2 等）
│   └── factory.go               # 当 3+ 个子命令共享客户端/配置时引入
├── status/
│   └── status.go                # 叶子命令单文件闭环：Options + NewCmd + Complete/Validate/Run
├── version/
│   └── version.go               # 叶子命令单文件闭环
└── <resource>/                  # 带二级动作的资源命令（如 sandbox、template）
    ├── <resource>.go            # 父命令 NewCmd<Resource> + 公共表格/输出辅助函数
    ├── <resource>_list.go       # ListOptions + NewCmdList + Complete/Validate/Run
    └── <resource>_create.go     # CreateOptions + NewCmdCreate + Complete/Validate/Run
```

### 叶子命令单文件骨架

每个叶子命令将 `Options`、`NewOptions`、`NewCmdX`、`Complete`、`Validate`、`Run` 放在同一文件是有意为之的设计：单个命令通常在 80～180 行左右，阅读和修改不需要在多个文件间反复跳转。

```go
type Options struct {
	ServerURL string
	AsJSON    bool
	Timeout   time.Duration

	cmdutil.IOStreams
}

func NewOptions(ioStreams cmdutil.IOStreams) *Options {
	return &Options{
		ServerURL: "http://127.0.0.1:8080",
		Timeout:   5 * time.Second,
		IOStreams: ioStreams,
	}
}

func NewCmdStatus(ioStreams cmdutil.IOStreams) *cobra.Command {
	o := NewOptions(ioStreams)
	cmd := &cobra.Command{
		Use:     "status",
		Short:   "Query control plane health",
		Example: statusExample,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.Complete(); err != nil {
				return err
			}
			if err := o.Validate(); err != nil {
				return err
			}
			return o.Run(cmd.Context())
		},
	}
	cmd.Flags().StringVar(&o.ServerURL, "server", o.ServerURL, "Control plane base URL")
	cmd.Flags().BoolVar(&o.AsJSON, "json", o.AsJSON, "Emit machine-readable JSON")
	cmd.Flags().DurationVar(&o.Timeout, "timeout", o.Timeout, "Request timeout")
	return cmd
}
```

### 根命令分组（Cobra v1.6+ 原生能力）

优先使用 Cobra 原生 `AddGroup`，避免手写复杂的自定义帮助模板：

```go
rootCmd := &cobra.Command{
	Use:           "myctl",
	Short:         "Control the platform",
	Version:       version.Get().String("myctl"),
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return cmd.Help()
	},
}
rootCmd.SetVersionTemplate("{{.Version}}\n")
rootCmd.AddGroup(
	&cobra.Group{ID: "basic", Title: "Basic Commands:"},
	&cobra.Group{ID: "troubleshooting", Title: "Troubleshooting and Debugging Commands:"},
)
```

### 何时演进引入 `Factory`？

初期子命令少时，各子命令直接绑定自己的参数更轻快；当 **3 个及以上子命令** 都需要共享服务端地址、鉴权凭据或客户端构造逻辑时，引入 `cmdutil.Factory`：

```go
type Factory interface {
	APIClient() (*apiclient.Client, error)
	GlobalOptions() *GlobalOptions
}
```

1. 将 `--server`、`--token`、`--timeout`、`--config` 绑定到 `rootCmd.PersistentFlags()`。
2. 在 `NewRootCommand` 中实例化 `f := cmdutil.NewFactory(globalOpts)`。
3. 传给每个 `NewCmdX(f, ioStreams)`，在各自的 `Complete(f)` 阶段通过 `f.APIClient()` 获取客户端。

### 用 `ExitError` 替代子命令内 `os.Exit`

```go
type ExitError struct {
	Code   int
	Err    error
	Silent bool // 已向 stdout 输出结构化结果时设为 true，避免重复打印 "Error: ..."
}
```

在 `main.go` 中统一收敛退出逻辑：

```go
func main() {
	command := cmd.NewDefaultCommand()
	if err := command.Execute(); err != nil {
		os.Exit(cmdutil.HandleError(command.ErrOrStderr(), err))
	}
}
```

这样既保留了清晰的 Unix 退出码约定（`0` 正常、`1` 运行/参数错误、`2` 健康检查未通过），又能让所有子命令在进程内被单元测试直接调用和断言。
