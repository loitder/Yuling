# 常驻守护进程与配置管理全链路规范（`onex` 原生架构）

本文档定义常驻服务端进程（如 `yl-master`、`ylet`）在 `pkg/options`、`pkg/server`、`pkg/app`、`cmd/<svc>` 与 `internal/<svc>` 之间的标准分工与配置加载机制。

---

## 1. 整体数据流与两级 Options 接口边界

```text
configs/<svc>.yaml                # 运维配置示例模板（与 ServerOptions 1:1 对齐）
        │ (-c / --config)
        ▼
pkg/app/config.go                 # 【全仓唯一 import viper】隔离 viper.New() + BindPFlag + UnmarshalExact
        │
        ▼
cmd/<svc>/app/options/options.go  # 根 ServerOptions (实现 app.NamedFlagSetOptions)
        │                         # 聚合 pkg/options.IOptions + 服务专属 IOptions
        │ opts.Config()           # 直接透传 *options.InsecureServingOptions / *options.GRPCOptions 指针（零字段搬运）
        ▼
internal/<svc>/server.go          # Config.NewServer() -> Server.Run(ctx)
                                  # 将纯业务 Handler (http.Handler / gRPC Service) 装配到 pkg/server
```

### 两类 Options 接口各司其职（不混用、不重叠）

1. **子系统配置积木：`pkg/options.IOptions`**
   ```go
   type IOptions interface {
       Validate() []error
       AddFlags(fs *pflag.FlagSet, fullPrefix string)
   }
   ```
   - `pkg/options` 中的通用组件（`InsecureServingOptions`、`GRPCOptions`）**1:1 照抄 `onexstack/onexstack/pkg/options`**，不自行增删字段或加魔改分支；新增通用组件（`TLSOptions`/`RedisOptions` 等）同样先从 onexstack 拷贝。服务专属子选项（如 `LeaseOptions`、`NodeOptions`）定义在 `cmd/<svc>/app/options`，同样实现 `IOptions`。
   - 采用**无参构造函数**（`NewInsecureServingOptions()`、`NewGRPCOptions()`），前缀在 `AddFlags(fs, "cluster-grpc")` 调用时传入，天然支持单进程挂载多个同类实例（如 `grpc` 与 `cluster-grpc`）。
   - 所有导出字段同时打 `json:"<kebab>" mapstructure:"<kebab>"` 双 tag；flag 名直接写 `fullPrefix+".<field>"`。
   - `pkg/server` 同样对齐 `onexstack/onexstack/pkg/server`（`RunOrDie` + `GracefulStop`），唯一业务定制是 `HTTPServer` 只设 `ReadHeaderTimeout`（不设 `WriteTimeout`，避免掐断流式 `/mcp`）；`ylet` 与 `yl-master` 的集群 gRPC 统一走标准 TCP，仅 `ylet <-> yl-shim` (`ttrpc`) 使用节点内 Unix Domain Socket。

2. **二进制根入口：`pkg/app.NamedFlagSetOptions` / `OptionsCompleter`**
   ```go
   type NamedFlagSetOptions interface {
       Flags() NamedFlagSets
       Validate() error
   }
   ```
   - 仅由 `cmd/<svc>/app/options.ServerOptions` 实现，负责按功能分组（`HTTP`、`Cluster`、`Node`、`Runtime`）挂载各子 `IOptions`，并在 `Validate() error` 中用标准库 `errors.Join(errs...)` 汇总所有子选项返回的 `[]error`。

---

## 2. 三端 1:1 点分命名与四级合并优先级

所有配置项的 **CLI Flag、YAML 路径、环境变量** 必须 1:1 对齐，统一采用 `kebab-case`：

| 配置来源 | 格式约定 | `yl-master` 示例 | `ylet` 示例 |
| :--- | :--- | :--- | :--- |
| **CLI Flag** | `--<section>.<field>` | `--http.addr`<br>`--cluster-grpc.addr`<br>`--lease.node-lease-ttl` | `--node.id`<br>`--grpc.network`<br>`--grpc.addr` |
| **YAML / `mapstructure`** | `<section>:` → `<field>:` | `http.addr`<br>`cluster-grpc.addr`<br>`lease.node-lease-ttl` | `node.id`<br>`grpc.network`<br>`grpc.addr` |
| **环境变量** | `<PREFIX>_<SECTION>_<FIELD>` | `YL_MASTER_HTTP_ADDR`<br>`YL_MASTER_CLUSTER_GRPC_ADDR`<br>`YL_MASTER_LEASE_NODE_LEASE_TTL` | `YLET_NODE_ID`<br>`YLET_GRPC_NETWORK`<br>`YLET_GRPC_ADDR` |

### 四级严格优先级（由低到高）

```text
NewServerOptions() 默认值  <  YAML 配置文件 (-c/--config)  <  环境变量 (<PREFIX>_*)  <  CLI 显式传入的 Flag
```

- **单点隔离 Viper 实现（`pkg/app/config.go`）**：
  - 每次运行创建独立 `v := viper.New()`，自动按二进制名设置前缀（`yl-master` → `YL_MASTER`）；
  - 遍历 `cmd.Flags()` 跳过框架保留的 `config`/`help`/`version` 后调用 `v.BindPFlag`，最后通过 **`v.UnmarshalExact(a.options)`** 解码——YAML 中只要拼错任意字段名立即启动报错，绝不静默忽略。
- **静态启动配置 vs 动态热更配置**：
  - 监听地址、超时、存储目录、控制面端点等基础设施参数属于静态启动配置；
  - 未来若引入不停服热更策略（如配额、限流、白名单），使用独立动态配置源，严禁运行期回写篡改启动期 `ServerOptions`。

---

## 3. 标准代码模板

### 3.1 `cmd/<svc>/app/options/options.go`（分组聚合 + 指针直传）

```go
type ServerOptions struct {
	HTTP        *pkgoptions.InsecureServingOptions `json:"http" mapstructure:"http"`
	ClusterGRPC *pkgoptions.GRPCOptions            `json:"cluster-grpc" mapstructure:"cluster-grpc"`
	Lease       *LeaseOptions                      `json:"lease" mapstructure:"lease"`
}

func NewServerOptions() *ServerOptions {
	httpOpts := pkgoptions.NewInsecureServingOptions()
	httpOpts.Addr = DefaultHTTPAddr // 监听默认值定义在 cmd/<svc>/app/options

	clusterGRPCOpts := pkgoptions.NewGRPCOptions()
	clusterGRPCOpts.Addr = DefaultClusterGRPCAddr

	return &ServerOptions{
		HTTP:        httpOpts,
		ClusterGRPC: clusterGRPCOpts,
		Lease:       NewLeaseOptions(),
	}
}

func (o *ServerOptions) Flags() app.NamedFlagSets {
	fss := app.NewNamedFlagSets()
	o.HTTP.AddFlags(fss.FlagSet("HTTP"), "http")
	clusterFS := fss.FlagSet("Cluster")
	o.ClusterGRPC.AddFlags(clusterFS, "cluster-grpc")
	o.Lease.AddFlags(clusterFS, "lease")
	return fss
}

func (o *ServerOptions) Validate() error {
	var errs []error
	errs = append(errs, o.HTTP.Validate()...)
	errs = append(errs, o.ClusterGRPC.Validate()...)
	errs = append(errs, o.Lease.Validate()...)
	return errors.Join(errs...)
}

func (o *ServerOptions) Config() (*ylmaster.Config, error) {
	return &ylmaster.Config{
		HTTPOptions:        o.HTTP,
		ClusterGRPCOptions: o.ClusterGRPC,
		Biz: masterbiz.Config{
			HeartbeatInterval: o.Lease.HeartbeatInterval,
			NodeLeaseTTL:      o.Lease.NodeLeaseTTL,
		},
	}, nil
}
```

### 3.2 `cmd/<svc>/app/server.go`（极薄三步启动）

```go
func run(opts *options.ServerOptions) app.RunFunc {
	return func(ctx context.Context) error {
		cfg, err := opts.Config()
		if err != nil {
			return fmt.Errorf("build config: %w", err)
		}
		srv, err := cfg.NewServer()
		if err != nil {
			return fmt.Errorf("create server: %w", err)
		}
		return srv.Run(ctx)
	}
}
```

### 3.3 `internal/<svc>/` 三层架构与 `server.go` 装配（对齐 `onex`）

每个常驻服务 `internal/<svc>/` 采用 `onex` 经典单向依赖三层拆分（**严格禁止跨层或反向依赖**）：

```text
handler/{http,grpc}  ──▶  biz (IBiz / biz/<domain>)  ──▶  store (IStore -> store/memory, store/redis)
       │                            │                              │
       └────────────────────────────┴──────────▶ model ◀───────────┘
```

- **`model/`**：纯领域实体（如 `NodeRecord`、`NodeState`），零传输/存储驱动依赖，消除 `store` 与 `biz` 循环引用。
- **`store/`（有状态控制面）或 `runtime/`（无状态节点代理）**：定义聚合工厂 `IStore` 与资源接口（如 `NodeStore`）及哨兵错误；具体实现下沉至子包（如 `store/memory/`、`store/redis/`），确保 `biz` 编译期不依赖具体后端。
- **`biz/`**：定义顶层门面 `IBiz`（如 `Nodes() nodebiz.NodeBiz`），按资源域拆分子包（`biz/node/`、`biz/sandbox/`），承载核心业务规则、租约编排与下游连接池；未来拆分独立 `cmd/yl-api` 时只需向 `handler/http` 注入远程 gRPC 版 `IBiz`。
- **`handler/{http,grpc}/`**：极薄传输适配层，只负责路由、参数绑定/校验、调用 `biz.IBiz` 与错误/响应编码，不手写 `net.Listen` 或优雅停机逻辑。控制面 HTTP 统一使用 `pkg/httpx`（`Gin` + `RequestID`/`Logger`/`Recovery` 中间件 + `WriteResponse`/`BindJSON`）；所有 gRPC 服务统一在 `pkgserver.NewGRPCServer` 中传入 `pkg/grpcx.DefaultServerOptions()`，业务错误统一返回 `pkg/errorsx.ErrorX` 由框架自动映射到 HTTP 状态码或 gRPC `status.Status`。
- **`server.go`**：唯一同时持有具体实现层的装配入口，在 `Config.NewServer()` 中自底向上组装 `store/runtime -> biz -> handler -> pkg/server`：

```go
type Config struct {
	HTTPOptions        *options.InsecureServingOptions
	ClusterGRPCOptions *options.GRPCOptions
	Store              store.IStore // 可选注入；默认 memory.NewStore
	Biz                biz.Config
}

func (c *Config) NewServer() (_ *Server, err error) {
	ds := c.Store
	if ds == nil {
		leaseTTL := c.Biz.NodeLeaseTTL
		if leaseTTL <= 0 {
			leaseTTL = biz.DefaultNodeLeaseTTL
		}
		ds = memory.NewStore(leaseTTL)
	}

	b, err := biz.NewBiz(ds, c.Biz)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = b.Close()
		}
	}()

	httpHandler, err := httphandler.NewHandler(b)
	if err != nil {
		return nil, err
	}
	httpSrv := pkgserver.NewHTTPServer(c.HTTPOptions, httpHandler)
	clusterHandler, err := grpchandler.NewHandler(b)
	if err != nil {
		return nil, err
	}
	grpcSrv, err := pkgserver.NewGRPCServer(c.ClusterGRPCOptions, grpcx.DefaultServerOptions(), func(reg grpc.ServiceRegistrar) {
		masterv1.RegisterClusterServiceServer(reg, clusterHandler)
	})
	if err != nil {
		return nil, err
	}
	return &Server{
		biz:     b,
		httpSrv: httpSrv,
		grpcSrv: grpcSrv,
	}, nil
}

func (s *Server) Run(ctx context.Context) error {
	defer func() { _ = s.biz.Close() }()

	go s.httpSrv.RunOrDie()
	go s.grpcSrv.RunOrDie()

	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), pkgserver.DefaultShutdownTimeout)
	defer cancel()

	var wg sync.WaitGroup
	for _, srv := range []pkgserver.Server{s.grpcSrv, s.httpSrv} {
		wg.Add(1)
		go func(child pkgserver.Server) {
			defer wg.Done()
			child.GracefulStop(shutdownCtx)
		}(srv)
	}
	wg.Wait()
	return nil
}
```

---

## 4. 新增配置项 / 新建守护进程 Checklist

- [ ] **归属判断**：跨服务通用的基础设施选项放入 `pkg/options/`；单服务专属参数在 `cmd/<svc>/app/options/options.go` 中按子域建 struct（禁止在 `ServerOptions` 顶层散落平铺字段），统一实现 `options.IOptions`。
- [ ] **三端对齐**：核对 `AddFlags` 的 `fullPrefix+".<field>"`、字段 `json:"<field>" mapstructure:"<field>"` 与 `configs/<svc>.yaml` 键名 100% 一致（`kebab-case`）。
- [ ] **零搬运装配**：`ServerOptions.Config()` 直接透传 `pkg/options` 指针至 `internal/<svc>.Config`，HTTP/gRPC 统一走 `pkg/server` 启动与优雅停机。
- [ ] **配置模板同步**：同步更新 `configs/<svc>.yaml`，确保示例配置与 `ServerOptions` 字段 1:1 对齐。
