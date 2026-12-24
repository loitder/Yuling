# Go CLI 与服务端架构模式（`onex` / `kubectl` 风格）

本文档整理了 `github.com/onexstack/onex` 与 Kubernetes `kubectl` 中经过大规模验证的两套互补 Cobra 架构模式。

---

## 1. 常驻守护进程 / 服务端模式（`cmd/<service>/` + `pkg/app`）

适用于长期运行的服务端进程（如 `apiserver`、`gateway`、`master`、`controller`、`worker`），特点是单一主入口但参数横跨多个子系统。

### 目录结构

```text
pkg/app/
├── app.go         # App 封装、函数式 Option、信号感知 Run/RunContext、--version、分组帮助渲染
└── options.go     # OptionsCompleter、OptionsValidator、FlagSetOptions、NamedFlagSetOptions、NamedFlagSets

cmd/<service>/
├── main.go        # 极简入口：app.NewApp().Run()
└── app/
    ├── server.go          # 装配 NewApp()，串联 Options -> Config -> NewServer -> Run(ctx)
    └── options/
        └── options.go     # ServerOptions：Flags()、Complete()、Validate()、Config()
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

### 守护进程启动生命周期

1. Cobra 解析命令行参数（由 `NamedFlagSets` 或 `FlagSetOptions` 绑定）。
2. 若传入 `--version`，直接打印 `version.Get().String(name)` 并以 `0` 退出，**不触发**后续校验与服务启动。
3. 若实现了 `OptionsCompleter`，执行 `Complete()`（去空白、填充推导默认值、规范化路径）。
4. 若实现了 `OptionsValidator`，执行 `Validate()`（用 `errors.Join` 聚合全部校验错误）。
5. 执行 `RunFunc(ctx)`，其中 `ctx` 由 `signal.NotifyContext(..., os.Interrupt, syscall.SIGTERM)` 驱动。
6. 在 `RunFunc` 内按序完成：`opts.Config()` → `server.New(*cfg)` → `srv.Run(ctx)`。

### 为什么要把 `Options` 和 `Config` 拆开？

- `Options` 是面向命令行/配置文件的原始输入载体（字符串、时长、Flag 绑定与校验逻辑）。
- `Config` 是面向运行时的已解析配置（合法地址、已构造好的客户端、TLS 配置、连接池等）。
- 拆分后 `internal/<service>` 完全不依赖 `cobra`/`pflag`，业务逻辑可以脱离命令行独立单测。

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
