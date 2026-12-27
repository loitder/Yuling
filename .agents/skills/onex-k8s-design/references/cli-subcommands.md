# 多子命令客户端 CLI 模式（`kubectl` / `onexctl` 风格）

本文档专门规范面向开发者与运维人员的多子命令客户端工具（如 `ylctl`），与常驻守护进程的 `pkg/app` + `pkg/options` 模式物理分离。

---

## 1. 目录结构

```text
cmd/<cli>/
└── main.go                      # 极薄入口：Execute() + cmdutil.HandleError()

internal/<cli>/cmd/
├── cmd.go                       # 根命令、cobra.Group 分组注册、全局 PersistentFlags
├── util/
│   ├── iostreams.go             # IOStreams{In, Out, ErrOut}（解耦全局 os.Stdout/os.Stderr）
│   ├── errors.go                # ExitError + HandleError()（无副作用保留退出码 2 等）
│   └── factory.go               # 当 3+ 个子命令共享客户端/配置时按需引入
├── status/
│   └── status.go                # 叶子命令单文件闭环：Options + NewCmd + Complete/Validate/Run
├── doctor/
│   └── doctor.go                # 叶子命令单文件闭环
├── version/
│   └── version.go               # 叶子命令单文件闭环
└── <resource>/                  # 带二级动作的资源命令（如 sandbox、template）
    ├── <resource>.go            # 父命令 NewCmd<Resource> + 公共表格/输出辅助函数
    ├── <resource>_list.go       # ListOptions + NewCmdList + Complete/Validate/Run
    └── <resource>_create.go     # CreateOptions + NewCmdCreate + Complete/Validate/Run
```

---

## 2. 叶子命令单文件闭环骨架

每个叶子命令将 `Options`、`NewOptions`、`NewCmdX`、`Complete`、`Validate`、`Run` 内聚在同一文件（通常 80～160 行），阅读和修改无需跨多文件跳转：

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

---

## 3. 根命令分组（Cobra 原生 `AddGroup`）

直接使用 Cobra v1.6+ 原生 `AddGroup`，避免手写复杂的自定义帮助模板：

```go
rootCmd := &cobra.Command{
	Use:           "ylctl",
	Short:         "ylctl controls the Yuling MicroVM sandbox platform",
	Version:       version.Get().String("ylctl"),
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

---

## 4. 用 `ExitError` 替代子命令内 `os.Exit`

子命令内部严禁直接调用 `os.Exit`（否则无法在进程内做单元测试），统一返回类型化 `ExitError` 并在 `cmd/<cli>/main.go` 收敛退出码：

```go
type ExitError struct {
	Code   int
	Err    error
	Silent bool // 已向 stdout 输出结构化 JSON/诊断报告时设为 true，避免重复打印 "Error: ..."
}
```

```go
func main() {
	command := cmd.NewDefaultYlctlCommand()
	if err := command.Execute(); err != nil {
		os.Exit(cmdutil.HandleError(command.ErrOrStderr(), err))
	}
}
```

---

## 5. 何时演进引入 `Factory`？

初期子命令较少时，各子命令直接绑定各自参数最清晰；当 **3 个及以上子命令** 共享服务端地址、鉴权凭据或客户端构造逻辑时，再引入 `cmdutil.Factory`：

1. 将 `--server`、`--token`、`--timeout` 上提到 `rootCmd.PersistentFlags()`；
2. 在根命令初始化 `f := cmdutil.NewFactory(globalOpts)` 并传给 `NewCmdX(f, ioStreams)`；
3. 在子命令 `Complete(f)` 阶段按需构造客户端。
