# `yl-vmm` — Yuling MicroVM Hypervisor 抽象与 Firecracker 驱动

> 面向 Yuling MicroVM 的超轻量 Rust Hypervisor 抽象层与 Firecracker 驱动（仅依赖 `tokio`、`serde_json`、`thiserror`，零 `hyper`/`reqwest` 依赖，不耦合客体协议 `yl-proto`）。  
> **关联文档**：[yl-vmm 详细设计](../../docs/design/yl-vmm.md) · [M1.1 设计总览](../../docs/design/README.md) · [总体架构（v2.0）](../../docs/architecture.md)

---

## 一、定位与核心设计原则

`yl-vmm` 处于宿主机侧 `yl-shim` 与底层虚拟化引擎（当前为 Firecracker，后续 M5 扩展自研 `rust-vmm`）之间，承担 **MicroVM 进程监管、生命周期状态机与控制面传输** 职责：

1. **统一状态机，跨后端一致**：由内部 `Lifecycle` 统一维护 `Created -> Running <-> Paused -> Exited`，所有非法迁移在发往 VMM 之前即返回 `Error::InvalidState`，保证不同 Hypervisor 后端对外语义完全一致。
2. **所有方法均为 `&self` + `Send + Sync`**：一个 `Vm` 实例可直接放入 `Arc` 供多个并发 RPC（如 `State`、`Wait`、`Exec`、`Kill`）共享，无需外层再加互斥锁。
3. **RAII 资源归属 + Cancel-Safe**：`FirecrackerVm` 独占底层子进程与其 UDS socket。无论是 `create` 失败、future 被超时取消，还是句柄被 `drop`，都会走同一条 reaper 路径终止进程并清理 socket（`console.log` 保留供诊断）。
4. **超时归调用方控制**：`yl-vmm` 内部不内置任意业务超时参数，调用方按需在外层用 `tokio::time::timeout(...)` 施加 deadline，所有异步操作均保证取消安全。
5. **严格单向分层**：`process.rs` 只管 OS 进程与日志尾，不依赖 `Api` 或 `Lifecycle`；`http.rs` 只管 UDS 上的 HTTP/1.1 报文，不认识 Firecracker；装配与协调集中在 `driver.rs`。

---

## 二、生命周期状态机与公开 API

```mermaid
stateDiagram-v2
    [*] --> Created: Hypervisor::create
    Created --> Running: Vm::start
    Running --> Paused: Vm::pause
    Paused --> Running: Vm::resume
    Created --> Exited: kill / 进程退出
    Running --> Exited: kill / Guest reboot / 进程崩溃
    Paused --> Exited: kill / 进程崩溃
    Exited --> [*]: drop
```

### 核心导出类型（[lib.rs](src/lib.rs)）

| 类型 / 常量 | 说明 |
| :--- | :--- |
| `Hypervisor`（sealed trait） | VMM 后端工厂，提供 `create(&self, spec: &VmSpec) -> Result<Self::Vm>`，返回处于 `Created` 状态的 VM |
| `Vm`（sealed trait） | 运行中的 MicroVM 句柄：`id`、`pid`、`console_log`、`state`、`start`、`pause`、`resume`、`connect`、`kill`、`wait` |
| `FirecrackerDriver` / `FirecrackerVm` | Firecracker 后端实现 |
| `VmSpec` / `DEFAULT_BOOT_ARGS` | Hypervisor 无关的 MicroVM 规格描述（ID、vCPU、内存、内核、启动参数、CoW 根盘、`run_dir`） |
| `VmState` / `VmExit` | 运行时状态与退出信息（`code`、`signal`、`at`）；Guest 正常 reboot 为 `code = Some(0)`，强杀为 `signal = Some(9)` |
| `Error` / `Result<T>` | 固定四类错误：`Io`、`Api`（保留 `fault_message`）、`Exited`（附带 `console.log` 末尾日志）、`InvalidState` |

> `Hypervisor` 与 `Vm` 均为 **sealed trait** 且使用原生 RPITIT（`-> impl Future + Send`），零 `async-trait` 堆分配开销，且后续 M2 增加 `snapshot` / `restore` 方法不会造成外部破坏性变更。

---

## 三、模块结构与依赖关系

```text
crates/yl-vmm/src/
├── lib.rs                 # 模块导出 + 编译期 Send/Sync 断言
├── spec.rs                # VmSpec 与 DEFAULT_BOOT_ARGS
├── state.rs               # VmState、VmExit 与跨后端共享的 Lifecycle 状态机
├── error.rs               # 统一四分类 Error 与 Result
├── hypervisor.rs          # sealed Hypervisor / Vm trait 定义
└── firecracker/
    ├── mod.rs             # 模块声明与 re-export
    ├── driver.rs          # FirecrackerDriver / FirecrackerVm 装配、wait_ready 就绪探测
    ├── process.rs         # 子进程拉起、单 reaper 任务、socket 清理、尾部定长读 console.log
    ├── api.rs             # Firecracker REST 端点封装（按观测 / 启动前配置 / 运行期控制分组）
    ├── http.rs            # 纯 UDS 一次性 HTTP/1.1 报文收发（响应上限 64 KiB）
    └── vsock.rs           # Firecracker hybrid vsock 的 CONNECT/OK 逐字节握手
```

```mermaid
flowchart LR
    Caller["yl-shim / 调用方"] -->|"Hypervisor / Vm"| Driver["firecracker/driver.rs"]
    Driver --> Proc["firecracker/process.rs"]
    Driver --> Api["firecracker/api.rs"]
    Driver --> Vsock["firecracker/vsock.rs"]
    Driver --> Life["state.rs (Lifecycle)"]
    Api --> Http["firecracker/http.rs"]
```

---

## 四、关键实现机制

### 1. `Lifecycle` 状态机（[state.rs](src/state.rs)）
- 使用 `tokio::sync::watch::Sender<VmState>` 同时支撑无锁读取 `state()` 与多观察者 `wait()`，配合异步 `Mutex<()>` 序列化 `transition(op, from, to, call)`，保证“校验状态 → 调 VMM → 写新状态”原子完成。
- `exited(VmExit)` 刻意绕过 `op` 锁直接覆盖状态：即使某次 VMM 调用正在进行中，只要进程退出，最终状态必定收敛为终态 `Exited`，不会被后续返回覆盖。

### 2. 进程监管与单 Reaper 模型（[process.rs](src/firecracker/process.rs)）
- **无阻塞初始化**：`Process::spawn` 为 `async fn`，将 `create_dir_all`、清理残留 socket（仅忽略 `NotFound`，权限/目录等异常立刻报错）以及打开/克隆 `console.log` 打包进**单次** `tokio::task::spawn_blocking`，不阻塞 Tokio worker 线程。
- **单 reaper + `watch::channel(false)`**：`Child` 移交唯一后台 reaper 任务；`Process::kill(&self)` 幂等发送 `true`，句柄 `Drop` 关闭 sender 同样触发终止，且 `Command::kill_on_drop(true)` 兜底运行时销毁。
- **清理顺序保证**：reaper 严格按「`wait` 子进程 → `spawn_blocking` 删除 `firecracker.sock` / `vsock.sock` → 回调 `on_exit(VmExit)`」执行，确保所有被 `vm.wait()` 唤醒的调用方看到的 `run_dir` 均已清理完毕。
- **有界且容错的崩溃日志**：`read_log_tail` 在 `spawn_blocking` 中仅从文件末尾 seek 读取最多 `4 KiB`（`LOG_TAIL_BYTES`），并用 `String::from_utf8_lossy` 解码取最后 8 行——防止串口大日志 OOM，也避免非法 UTF-8 字节导致崩溃诊断信息丢失。

### 3. 事件驱动就绪探测（[driver.rs](src/firecracker/driver.rs)）
- `wait_ready` 使用 `tokio::select! { biased; ... }` 同时监听 `lifecycle.wait()` 与 `api.ping()` 探测循环：
  - 若 Firecracker 启动即崩溃，零延迟返回 `Error::Exited { exit, log_tail }`；
  - 仅对启动期瞬态 I/O 错误（`NotFound`、`ConnectionRefused` 及崩溃瞬间可能出现的 `ConnectionReset` / `BrokenPipe` / `UnexpectedEof`）按 `5ms` 间隔重试；
  - 永久性错误（如权限不足、`Error::Api` 4xx/5xx）立即失败，不会空转至超时。

### 4. 轻量传输层（[http.rs](src/firecracker/http.rs) & [vsock.rs](src/firecracker/vsock.rs)）
- **`http.rs`**：每次调用新建 UDS 连接发送单次 HTTP/1.1 请求，避免连接池状态污染；响应总长度限制为 `64 KiB`，畸形/截断/超限统一返回 `io::ErrorKind::InvalidData`。
- **`vsock.rs`**：连接宿主机侧 `vsock.sock` 发送 `CONNECT <guest_port>\n`，**逐字节**读取回复行（上限 32 字节），防止缓冲区预读吞掉紧随其后的 Guest 业务字节流；对端提前 EOF 映射为 `ConnectionRefused` 表示 Guest 尚未监听，便于上层重试。

---

## 五、使用示例

```rust
use std::path::PathBuf;
use std::time::Duration;
use tokio::time::timeout;
use yl_vmm::{DEFAULT_BOOT_ARGS, FirecrackerDriver, Hypervisor, Vm, VmSpec};

async fn run_vm() -> yl_vmm::Result<()> {
    let driver = FirecrackerDriver::new("/usr/local/bin/firecracker");
    let spec = VmSpec {
        id: "0123456789abcdef0123456789abcdef".to_owned(),
        vcpus: 1,
        mem_mib: 128,
        kernel: PathBuf::from("/var/lib/yuling/assets/vmlinux"),
        boot_args: DEFAULT_BOOT_ARGS.to_owned(),
        rootfs: PathBuf::from("/var/lib/yuling/sandboxes/demo/rootfs.ext4"),
        run_dir: PathBuf::from("/run/yuling/sandboxes/demo"),
    };

    // 调用方自行控制截止时间；超时被 drop 时自动终止并清理 Firecracker。
    let vm = timeout(Duration::from_secs(5), driver.create(&spec))
        .await
        .expect("create deadline exceeded")?;

    vm.start().await?;
    let _stream = vm.connect(9000).await?;

    vm.pause().await?;
    vm.resume().await?;

    vm.kill();
    let exit = vm.wait().await;
    println!("vm exited: {exit}");
    Ok(())
}
```

---

## 六、测试与验证

`yl-vmm` 仅保留高信号单测与集成测试（均可在 macOS / Linux 本地直接运行，无需 KVM）：

| 测试文件 | 覆盖要点 |
| :--- | :--- |
| [src/state.rs](src/state.rs) | 合法/非法状态迁移、失败不改状态、`Exited` 覆盖进行中迁移并唤醒全部 waiter |
| [src/firecracker/process.rs](src/firecracker/process.rs) | `read_log_tail_sync` 非 UTF-8 容错与超 `4 KiB` 截断；`remove_if_exists` 忽略 `NotFound` 且传播目录等真实错误 |
| [src/firecracker/driver.rs](src/firecracker/driver.rs) | `wait_ready` 遇到永久 `Error::Api` 立即失败不死等 |
| [src/firecracker/http.rs](src/firecracker/http.rs) | 分块响应解析、非 2xx 保留 body、畸形/截断/超限拒绝 |
| [src/firecracker/vsock.rs](src/firecracker/vsock.rs) | `OK` 握手不吞后续字节、EOF 映射 `ConnectionRefused`、非法/超长回复拒绝 |
| [tests/lifecycle.rs](tests/lifecycle.rs) | 基于脚本模拟 Firecracker 的全生命周期端到端测试（`create` 请求序、`start`/`pause`/`resume`/`kill`/`wait`、Guest reboot、API 拒绝清理、取消清理、早期崩溃带日志尾） |

```bash
# 运行 yl-vmm 全部单测与集成测试（含 doc-tests）
cargo test -p yl-vmm

# 生成并校验 rustdoc 文档链接
cargo doc --no-deps -p yl-vmm

# 全仓静态检查与跨平台 musl clippy 验证
make check

# Lima 真机端到端烟测（create -> start -> pause -> resume -> ping -> kill -> wait -> delete）
make lima-smoke-m1
```
