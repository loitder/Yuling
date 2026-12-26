# 配置管理架构与工程规范（`onex` + Kubernetes + CubeSandbox 实践）

本文档定义 Go 服务端在「命令行 Flag + YAML 配置文件 + 环境变量 + 运行时 Config」全链路的统一架构与编码规范，确保配置系统高复用、零全局状态、强校验、防漂移。

---

## 1. 配置四层架构与依赖红线

```text
configs/<svc>.yaml                # 运维配置示例模板（与代码同步，受单元测试门禁保护）
        │
        ▼ (-c / --config)
pkg/app/config.go                 # 【全仓库唯一 import viper 的位置】
        │                         #   viper.New() + BindPFlag + UnmarshalExact
        ▼
cmd/<svc>/app/options/options.go  # 聚合 pkg/options/* + 专属子 Options（零 viper 依赖）
        │                         #   Flags() -> Complete() -> Validate() -> Config()
        ▼
internal/<svc>/server.go          # 运行时 Config -> Complete() CompletedConfig -> New() -> Run(ctx)
                                  #   （零 viper、零 cobra/pflag 依赖）
```

### 三条不可违背的依赖红线

1. **`viper` 只允许出现在 `pkg/app/config.go` 一处**：`pkg/options/`、`cmd/*/app/options/` 与 `internal/*` 一律**零 `viper` 依赖**，只使用纯 `mapstructure:"..."` struct tag。未来若需替换配置引擎，只需改动单个文件。
2. **严禁使用全局 `viper.*` 单例**：每次命令执行在 `pkg/app/config.go` 内创建独立的 `v := viper.New()`，避免进程内多实例或 `go test -race ./...` 并发测试互相污染。
3. **严禁手写反射扫描或 Flag 回放胶水**：只要严格遵守下方「三端 1:1 点分命名规范」，`v.BindPFlag` 即由 Viper 原生完成环境变量已知键注册与 `flag.Changed` 优先级合并。

---

## 2. 三端 1:1 命名规范（Flag / YAML / Env）

所有配置项必须保证 **CLI Flag、YAML 路径、环境变量名** 三端一一对应，统一采用 **`kebab-case`**（单词间用 `-` 连接，层级间用 `.` 连接）：

| 配置来源 | 命名格式 | `yl-master` 示例 | `ylet` 示例 |
| :--- | :--- | :--- | :--- |
| **CLI Flag** | `--<section>.<field>` | `--http.addr`<br>`--cluster-grpc.shutdown-timeout`<br>`--lease.node-lease-ttl` | `--node.id`<br>`--grpc.endpoint`<br>`--runtime.containerd-socket` |
| **YAML / `mapstructure` tag** | `<section>:` → `<field>:` | `http.addr`<br>`cluster-grpc.shutdown-timeout`<br>`lease.node-lease-ttl` | `node.id`<br>`grpc.endpoint`<br>`runtime.containerd-socket` |
| **环境变量** | `<PREFIX>_<SECTION>_<FIELD>`<br>（全大写，`.` 与 `-` 均转 `_`） | `YL_MASTER_HTTP_ADDR`<br>`YL_MASTER_CLUSTER_GRPC_SHUTDOWN_TIMEOUT`<br>`YL_MASTER_LEASE_NODE_LEASE_TTL` | `YLET_NODE_ID`<br>`YLET_GRPC_ENDPOINT`<br>`YLET_RUNTIME_CONTAINERD_SOCKET` |

- **环境变量前缀**：默认按二进制名自动归一化（`yl-master` → `YL_MASTER`，`ylet` → `YLET`），天然避免同宿主机/同 Shell 启动多个组件时环境变量碰撞；如需自定义前缀，可通过 `app.WithEnvPrefix("...")` 显式覆盖。
- **多实例复用子选项**：`pkg/options` 里的通用子选项（如 `HTTPOptions`、`GRPCOptions`）通过 Functional Option（如 `WithGRPCPrefix("cluster-grpc")`、`WithHTTPPrefix("admin-http")`）声明自己的点分前缀，结构体内部 `mapstructure` tag 仍保持短字段名（`addr`、`endpoint`、`shutdown-timeout`），外层 `ServerOptions` 用同名前缀打 tag（`mapstructure:"cluster-grpc"`）。

---

## 3. 合并优先级与严格解码机制

### 3.1 四级严格优先级（由低到高）

```text
NewServerOptions() 构造默认值  <  YAML 配置文件 (-c/--config)  <  环境变量 (<PREFIX>_*)  <  CLI 显式传入的 Flag
```

- **未显式传入的 CLI Flag 不会覆盖 YAML/Env**：Viper 内部通过 `pflag.Flag.Changed` 判断，只有用户在命令行真正敲出来的 `--flag` 才会盖掉 YAML 和环境变量。
- **缺省配置文件不报错，显式指定必须存在**：不传 `-c` 时只生效「构造默认值 + 环境变量 + CLI Flag」；显式传入 `-c path` 但文件不存在或语法非法时立即返回清晰错误。

### 3.2 `pkg/app/config.go` 标准实现（~60 行零魔法）

```go
func (a *App) loadConfig(cmd *cobra.Command) error {
	if a.noConfig || a.options == nil {
		return nil
	}

	v := viper.New()
	if a.envPrefix != "" {
		v.SetEnvPrefix(a.envPrefix)
	}
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.AutomaticEnv()

	if cfgPath := strings.TrimSpace(a.configFile); cfgPath != "" {
		v.SetConfigFile(cfgPath)
		if err := v.ReadInConfig(); err != nil {
			return fmt.Errorf("read config file %q: %w", cfgPath, err)
		}
	}

	var bindErr error
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if bindErr != nil {
			return
		}
		// 跳过框架保留的全局 Flag，确保 UnmarshalExact 严格校验生效。
		switch f.Name {
		case "config", "help", "version":
			return
		}
		if err := v.BindPFlag(f.Name, f); err != nil {
			bindErr = fmt.Errorf("bind flag --%s: %w", f.Name, err)
		}
	})
	if bindErr != nil {
		return bindErr
	}

	// 严格模式：YAML 中只要拼错任意字段名（如 http.adrr）立即启动失败，绝不静默忽略。
	if err := v.UnmarshalExact(a.options); err != nil {
		return fmt.Errorf("decode config: %w", err)
	}
	return nil
}
```

> **为什么用 `VisitAll` + `v.BindPFlag` 而不是 `v.BindPFlags(cmd.Flags())`？**  
> 因为 `cmd.Flags()` 包含框架保留的 `config`、`help`、`version` 三个全局 Flag；若直接全量绑定，调用 `v.UnmarshalExact(a.options)` 时会因 `ServerOptions` 没有这三个字段而误报。跳过这三个保留名后，既能 100% 绑定业务选项，又能保留 `UnmarshalExact` 严格抓错能力。

---

## 4. `Complete()` 与 `Validate()` 分工及错误聚合规范

- **`Complete() error`（归一化与推导默认值）**：
  - 负责 `strings.TrimSpace`、补齐依赖其他字段推导出的默认值（如 `AdvertiseEndpoint` 为空时推导为 `GRPC.Endpoint`）；
  - 不做业务合法性判错。
- **`Validate() error`（纯只读校验 + 一次性暴露全部错误）**：
  - 使用 Go 1.20+ 标准库 **`errors.Join(errs...)`** 聚合所有校验失败项，替代 `k8s.io/apimachinery/pkg/util/errors.NewAggregate`（零 K8s 重依赖、自动过滤 `nil`、原生兼容 `errors.Is`/`errors.As`、多行错误更易读）；
  - 校验错误信息必须携带准确的 Flag 名（如 `--lease.node-lease-ttl (5s) must exceed --lease.heartbeat-interval (5s)`），方便运维直接定位修改；
  - 严禁在 `Validate()` 里修改结构体字段或执行网络/磁盘副作用。

---

## 5. 静态启动配置 vs 动态热更配置（动静分离）

借鉴 CubeSandbox 的生产实践，严格区分两类配置：

| 类型 | 载体与路径 | 生效时机 | 约束 |
| :--- | :--- | :--- | :--- |
| **静态启动配置** | `configs/<svc>.yaml` + `-c/--config` + Env + CLI Flag | 进程启动期加载一次，经 `Complete → Validate → Config → CompletedConfig` 冻结 | 覆盖监听地址、超时、存储路径、控制面端点、租约周期等基础设施配置 |
| **动态运行期配置**（按需引入） | 独立文件（如 `dynamicconf/conf.yaml`）或外部存储（Redis/ETCD） | 运行期热加载（带 `tmp → fsync → rename` 原子写盘与红线校验） | 仅用于节点配额、限流阈值、出向域名白名单等需不停服调整的策略；**严禁**回写修改启动期 `ServerOptions` |

---

## 6. 必须配套的测试门禁

1. **框架层门禁（`pkg/app/config_test.go`）**——修改 `pkg/app/config.go` 时必须保证 6 类用例全绿：
   - 无配置/无 Env 时完整保留构造函数默认值；
   - `-c file.yaml` 正确覆盖字符串、`time.Duration`、`bool` 等字段；
   - 无 YAML 文件时环境变量依然生效，有 YAML 时环境变量覆盖 YAML；
   - 命令行显式 `--section.field` 覆盖 YAML 与 Env，且未传入的字段仍保留 YAML 值；
   - YAML 中存在拼错/未知 key 时，`UnmarshalExact` 立即返回含错误 key 名的错误；
   - 显式 `-c /not/exist.yaml` 时返回清晰的文件读取错误。
2. **服务层防漂移门禁（`cmd/<svc>/app/server_test.go`）**：
   - 每个守护进程必须在测试中直接加载仓库内真实的 `configs/<svc>.yaml`（配合一个 CLI 显式覆写参数）跑通 `RunContext`，验证 `loadConfig → Complete → Validate` 全流程通过，从根源杜绝 `configs/*.yaml` 示例模板与代码字段漂移。

---

## 7. 新增配置项 / 新建守护进程 Checklist

为新服务或现有服务新增配置项时，按顺序核对以下 5 步：

- [ ] **判断是否跨服务复用**：若属于 HTTP / gRPC / Redis / DB / TLS / Metrics 等通用能力，放入 `pkg/options/` 并支持 `With<Name>Prefix`；否则在 `cmd/<svc>/app/options/options.go` 中归入对应子选项 struct（禁止平铺）。
- [ ] **三端命名对齐**：确认 `AddFlags` 的 `--<section>.<field>`、`mapstructure:"<field>"`（及外层 `mapstructure:"<section>"`）与 `configs/<svc>.yaml` 路径 100% 一致（全部使用 `kebab-case`）。
- [ ] **补全校验与翻译**：在子选项实现 `Complete()` / `Validate()`（聚合错误用 `errors.Join`），并在 `ServerOptions.Config()` 中显式映射到 `internal/<svc>.Config`。
- [ ] **同步配置示例**：更新 `configs/<svc>.yaml`（含注释说明 CLI Flag 与环境变量前缀示例）。
- [ ] **补齐防漂移测试**：在 `cmd/<svc>/app/server_test.go` 中校验真实 YAML 加载、CLI 覆写与边界错误，并执行 `go test -race ./...`。
