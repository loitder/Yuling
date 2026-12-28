# Go 并发、HTTP 加固与错误处理参考

## 1. 优雅停机标准模式（优先复用 `pkg/server`）

常驻守护进程的 HTTP / gRPC 监听与停机排空应直接复用 `pkg/server`（照抄 `onexstack/onexstack/pkg/server` 的 `HTTPServer` / `GRPCServer`：`RunOrDie()` + `GracefulStop(ctx)`），不要在业务包里重复手写启停循环，也不要在 `pkg/options` 中绑定 Listener 或自造复杂的预绑定状态机。

```go
// onex 标准编排范式：
// 1. NewGRPCServer 在构造期直接 net.Listen（端口冲突立即报错，且 Run 前已处于 LISTEN 状态）
// 2. Run(ctx) 并发拉起 go srv.RunOrDie()，主协程阻塞等待 <-ctx.Done()
// 3. 收到退出信号后，基于 context.Background() 创建带超时的 shutdownCtx 并发执行 GracefulStop
go s.httpSrv.RunOrDie()
go s.grpcSrv.RunOrDie()

<-ctx.Done()

shutdownCtx, cancel := context.WithTimeout(context.Background(), pkgserver.DefaultShutdownTimeout)
defer cancel()
// 并发 GracefulStop 各 server...
```

关键细节：
- `shutdownCtx` 必须以 `context.Background()` 为父上下文（不能复用已取消的 `ctx`）。
- HTTP 服务过滤 `http.ErrServerClosed`（且 `Shutdown` 超时后降级调用 `srv.Close()` 避免 SSE/流式长连接挂死），gRPC 服务过滤 `grpc.ErrServerStopped`（且超时后降级调用 `grpcServer.Stop()`）。
- `ylet` 在 `NewServer(ctx)` 中先跑 preflight 检查再调 `NewGRPCServer` 绑定端口；这样 preflight 失败不会占端口，成功则返回时监听已就绪，不会与 `registrar.Run(ctx)` 产生竞态。
- `http.Server` 始终配置 `ReadHeaderTimeout`（防慢速头攻击），承载 SSE / Streamable HTTP（如 `/mcp`）的实例不要设置短 `WriteTimeout`。

## 2. HTTP 与 Unix Domain Socket 客户端加固

- 生产代码禁止直接使用 `http.DefaultClient`（默认无超时）。
- 始终构造带 `Timeout` 的独立 `*http.Client`，并使用 `io.LimitReader` 限制响应体读取大小：

```go
const maxResponseBytes = 2 * 1024 * 1024

req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
if err != nil {
	return nil, err
}
resp, err := c.httpClient.Do(req)
if err != nil {
	return nil, fmt.Errorf("dial %s: %w", c.endpoint, err)
}
defer resp.Body.Close()

body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
if err != nil {
	return nil, fmt.Errorf("read response: %w", err)
}
```

- 访问 Unix Domain Socket 时，在独立的 `*http.Transport` 上覆写 `DialContext`，通过 `net.Dialer.DialContext(ctx, "unix", sockPath)` 建立连接。

## 3. Goroutine 所有权规则

1. **启动前明确退出路径。** 写下 `go fn()` 之前，必须能明确说出 `fn` 在什么条件下返回。
2. **上下文按参传递，不进结构体。** 后台循环服务通过 `Start(ctx)` / `Run(ctx)` 接收上下文，而不是保存在 `New(ctx)` 的结构体字段中。
3. **扇出并发优先使用 `sync.WaitGroup` 或 `errgroup.WithContext`，** 少手写复杂的自定义完成信号通道。
4. **向无缓冲通道发送数据时必须 `select` 监听 `ctx.Done()`，** 防止接收方提前退出导致永久阻塞。

## 4. 错误分级设计模式

### 哨兵错误 vs 类型化错误 vs 包装错误

| 适用场景 | 推荐模式 | 调用方判断方式 |
| :--- | :--- | :--- |
| 固定业务状态（无需额外字段） | `var ErrNotFound = errors.New("sandbox not found")` | `errors.Is(err, ErrNotFound)` |
| 携带结构化元数据（HTTP 状态码、退出码等） | `type APIError struct { Status int; Code, Message string }` | `var apiErr *APIError; errors.As(err, &apiErr)` |
| 多字段参数校验 | `errors.Join(errs...)` | 输出完整错误列表，且同时保留每个子错误的 `Is`/`As` 语义 |
| 跨调用层补充上下文 | `fmt.Errorf("load template %q: %w", id, err)` | 保留完整 unwrap 错误链 |

### 错误文本风格

- 英文错误信息首字母小写、末尾不加标点（专有名词或缩写如 `HTTP`、`JSON`、`KVM` 除外）。
- 包含关键输入标识（如 `%q` 打印路径或 ID），确保只看日志即可定位问题。
- 遵循“只处理一次”原则：在底层返回错误，在最外层（HTTP Handler / CLI `main` / 后台任务边界）统一记录日志或渲染提示。
