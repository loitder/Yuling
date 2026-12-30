# `crates/yl-vmm` 详细设计：Hypervisor 抽象与 Firecracker 驱动

> **所属仓库路径**：`crates/yl-vmm/`（以及承接它的 `crates/yl-shim/src/{sandbox,guest}.rs`）  
> **当前范围**：M1.1 —— `create / start / pause / resume / connect / kill / wait`  
> **演进目标**：M1.2（Task RPC 接线、Jailer、优雅关机）、M1.3（`virtio-net`）、M2（Snapshot/Restore）、M5（自研 `rust-vmm` 后端）  
> **关联文档**：[M1.1 设计总览](README.md) · [总体架构（v2.0）](../architecture.md)

---

## 一、六条贯穿全链路的语义

从 `yl-master` 到 Firecracker 的每一层只做翻译，不自己发明新概念：

| # | 语义 | 约定 |
| :--- | :--- | :--- |
| S1 | **同一个 ID** | `SandboxId`（32 位十六进制）就是 master 的沙箱 ID、containerd 的 task ID、Firecracker 的 `--id`，也是 `sandboxes/<id>` 和 `run/sandboxes/<id>` 的目录名 |
| S2 | **同一个状态机** | `VmState { Created, Running, Paused, Exited }` 由 yl-vmm 维护，是**唯一的运行时状态来源**；containerd 的 `Status` 直接由它映射 |
| S3 | **同一种退出语义** | `VmExit { code, signal, at }`。Guest 自己 reboot 时 Firecracker 以 `code = 0` 退出，被 kill 时 `signal = 9`；containerd 的 `exit_status` 取 `code`，没有 `code` 时取 `128 + signal` |
| S4 | **错误分类固定** | yl-vmm 只有 4 种错误，每种对应一个确定的 ttrpc 状态码（见第六节） |
| S5 | **资源归属靠 RAII** | `Sandbox` 拥有 `ClonedDisk` 和 `Vm`，`Vm` 拥有 VMM 进程和它的 socket。谁拥有谁负责释放，drop 顺序就是释放顺序 |
| S6 | **截止时间由调用方决定** | deadline 从 master 的请求开始，经 gRPC、ttrpc 传到 shim，最后由 shim 用 `tokio::time::timeout` 包住调用。yl-vmm 和 `Sandbox` 都没有超时参数，只保证被取消时是安全的 |

---

## 二、生命周期映射

| master 状态 / 操作 | containerd Task RPC | `Sandbox` | yl-vmm | Firecracker | yld | `VmState` |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `Creating` | `Create` | `create()` | `Hypervisor::create(&VmSpec)` | spawn；`PUT /machine-config`、`/boot-source`、`/drives/rootfs`、`/vsock` | — | 无 → `Created` |
| `Creating` → `Running` | `Start` | `start()` | `Vm::start()` | `PUT /actions InstanceStart` | `Ping` 返回 `Pong`，说明已就绪 | `Created` → `Running` |
| `Pausing` → `Paused` | `Pause` | `pause()` | `Vm::pause()` | `PATCH /vm Paused` | — | `Running` → `Paused` |
| `Resuming` → `Running` | `Resume` | `resume()` | `Vm::resume()` | `PATCH /vm Resumed` | — | `Paused` → `Running` |
| `Deleting` | `Kill(SIGKILL)` | `kill()` | `Vm::kill()` | SIGKILL | — | 任意 → `Exited` |
| — | `Wait` | `wait()` | `Vm::wait()` | 回收进程 | — | 返回 `VmExit` |
| `Deleting` → 已删除 | `Delete` | `delete(self)` | drop `Vm` | 删除 socket | — | 必须已是 `Exited` |
| 查询 | `State` | `state()` | `Vm::state()` | — | — | 只读 |
| Guest 自己退出 | 上报 `TaskExit` | `wait()` 返回 | 回收任务发现进程退出 | 进程以 0 退出 | `sync` 后 reboot | → `Exited` |

`create` 和 `start` 分成两步，因为 Firecracker 的 `Not started`（已配置、vCPU 未运行）和 containerd 的 `CREATED` 本来就是同一个阶段。M2 的快照恢复也走这条路：`create` 时用 `resume_vm=false` 加载快照，`start` 时再 resume。

```mermaid
stateDiagram-v2
    [*] --> Created: create
    Created --> Running: start
    Running --> Paused: pause
    Paused --> Running: resume
    Created --> Exited: kill / 进程退出
    Running --> Exited: kill / Guest reboot / 进程崩溃
    Paused --> Exited: kill / 进程崩溃
    Exited --> [*]: delete
```

- 状态迁移是否合法**统一在 yl-vmm 里检查**。非法操作返回 `InvalidState { op, state }`，请求不会发给 VMM，所以 M5 的第二个后端会得到完全相同的语义。
- master 的 `Pausing` 和 `Resuming` 是控制面上的过渡态，只存在于 RPC 进行期间，不下沉到 yl-vmm。

---

## 三、模块划分

```text
crates/yl-vmm/src/
├── lib.rs               模块声明、re-export、编译期检查 Send/Sync
├── spec.rs              VmSpec、DEFAULT_BOOT_ARGS
├── state.rs             VmState、VmExit；crate 内部的 Lifecycle（状态机，所有后端共用）
├── error.rs             Error（Io / Api / Exited / InvalidState）、Result
├── hypervisor.rs        sealed 的 Hypervisor 和 Vm Trait
└── firecracker/
    ├── mod.rs           只有 mod 声明和 pub use
    ├── driver.rs        FirecrackerDriver（create 编排与 wait_ready）、FirecrackerVm（用 Lifecycle 和 Api 实现 Vm）
    ├── api.rs           REST 端点，按观测 / 启动前配置 / 运行期控制分组
    ├── process.rs       拉起进程、单 reaper 回收任务（on_exit 回调）、尾部定长日志读取
    ├── http.rs          在 UDS 上发一次 HTTP/1.1 请求，不认识 Firecracker
    └── vsock.rs         hybrid vsock 的 CONNECT 握手

crates/yl-shim/src/
├── sandbox.rs           Sandbox：磁盘和 VM 的聚合，containerd 语义只在这一层翻译
└── guest.rs             yld 客户端：在 Vm::connect 返回的流上收发 yl-proto 帧
```

```mermaid
flowchart LR
    Sandbox["yl-shim Sandbox"] -->|"H: Hypervisor"| Driver["firecracker/driver.rs"]
    Sandbox --> Guest["yl-shim guest"]
    Guest -->|"Vm::connect -> UnixStream"| Driver
    Driver --> Proc["process.rs"]
    Driver --> Api["api.rs"]
    Driver --> Vsock["vsock.rs"]
    Driver --> Life["state.rs Lifecycle"]
    Api --> Http["http.rs"]
```

依赖只有 `serde_json`、`thiserror` 和 `tokio`。yl-vmm 不依赖 `yl-proto`：Guest 协议只在 yl-shim 的 `guest.rs` 里出现。

---

## 四、公开 API

```rust
pub trait Hypervisor: Sealed + Send + Sync {
    type Vm: Vm;
    fn create(&self, spec: &VmSpec) -> impl Future<Output = Result<Self::Vm>> + Send; // 返回 Created 状态的 VM
}

pub trait Vm: Sealed + Send + Sync + 'static {
    fn id(&self) -> &str;
    fn pid(&self) -> Option<u32>;
    fn console_log(&self) -> &Path;
    fn state(&self) -> VmState;
    fn start(&self)  -> impl Future<Output = Result<()>> + Send;  // Created -> Running
    fn pause(&self)  -> impl Future<Output = Result<()>> + Send;  // Running -> Paused
    fn resume(&self) -> impl Future<Output = Result<()>> + Send;  // Paused -> Running
    fn connect(&self, guest_port: u32) -> impl Future<Output = Result<UnixStream>> + Send; // 只在 Running 时允许
    fn kill(&self);                                                // 不等待，可重复调用
    fn wait(&self) -> impl Future<Output = VmExit> + Send;        // 可多个调用方同时等
}

pub struct FirecrackerDriver { /* bin */ }   // impl Hypervisor<Vm = FirecrackerVm>
pub struct FirecrackerVm { /* id, lifecycle, process, api */ }
```

- **所有方法都只需要 `&self`**：一个 VM 句柄可以放进 `Arc`，交给并发的 containerd RPC 共用。
- **Trait 是 sealed 的**，只有本 crate 能实现。所以 M2 往里加 `snapshot` / `restore` 不会破坏外部代码。
- **Trait 方法用原生 RPITIT（`-> impl Future + Send`）写**，不依赖 `async-trait`。代价是不能做成 `dyn` 对象，所以 shim 写成泛型 `Sandbox<V: Vm>`；M5 时在入口处按配置 `match` 一次选实现。

---

## 五、关键机制

### 5.1 `Lifecycle`：唯一的状态来源

```rust
pub(crate) struct Lifecycle {
    state: watch::Sender<VmState>,   // 同时支撑 state()、wait() 和迁移检查
    op: tokio::sync::Mutex<()>,      // 让「检查状态 -> 调用 VMM -> 写入新状态」成为原子操作
}
```

- `transition(op, from, to, call)`：当前状态是 `from` 时才执行 `call`，成功后切换到 `to`；否则返回 `InvalidState`，`call` 不会执行。
- `exited(exit)` 只由回收任务调用，会**覆盖**任何状态，包括还在进行中的迁移：如果 `start` 在执行过程中进程退出了，最终状态是 `Exited`，而不是 `Running`。
- `wait()` 订阅 watch channel，等状态变成 `Exited`。可以有任意多个调用方同时等，退出后再调用会立即返回。

### 5.2 回收任务：唯一回收进程的地方

拉起进程后，`Child` 交给一个独立的 tokio 任务，`process.rs` 通过 `on_exit` 回调与 `Lifecycle` 解耦：

```rust
let exited = tokio::select! {
    biased;
    status = child.wait() => Some(status),                         // Guest reboot 或进程崩溃
    _ = kill_rx.wait_for(|&killed| killed) => None,                // 收到 kill()，或者 Vm 被 drop
};
// 若 exited 为 None，先 start_kill() 再 child.wait().await；
// 之后在 spawn_blocking 中删除 firecracker.sock 和 vsock.sock，最后回调 on_exit(VmExit) -> lifecycle.exited(exit)
```

- `Vm::kill()` 就是 `kill_tx.send_replace(true)`。`Vm` 被 drop 时 `kill_tx` 也被 drop，`wait_for` 返回 `Err`，同样会杀掉进程。所以**显式 kill、create 失败、create 被取消、正常 drop 走的是同一条路径**。
- `kill_on_drop(true)` 作为最后兜底：即使 tokio runtime 先被销毁、回收任务没来得及运行，进程也会被杀掉。
- **不用 `pidfd`**：`Child` 在被回收前一直以僵尸进程占着 PID，不会被复用。
- **不发 SIGTERM**：aarch64 上没有 `SendCtrlAltDel`，SIGTERM 对 Guest 来说和 SIGKILL 没区别。优雅关机在 M1.2 由 yld 执行 `sync` 和 `reboot(2)` 完成，宿主侧只需要 `wait()`。

### 5.3 `create`

1. 新建 `Lifecycle`（初始状态 `Created`），然后 `Process::spawn(...).await`：在单次 `spawn_blocking` 中创建 `run_dir`、清理残留 socket（仅忽略 `NotFound`）、打开/克隆 `console.log`，再以 `--api-sock`、`--id`、`--level Error` 启动 Firecracker，并通过 `on_exit` 回调把退出事件桥接到 `lifecycle.exited(...)`。
2. `driver::wait_ready`：用 `tokio::select! { biased; ... }` 并行等待 `lifecycle.wait()` 与每 5ms 一次的 `GET /` 探测。仅对启动期瞬态连接错误重试，遇到权限不足或 `Error::Api` 立即失败；若进程退出，则异步读取 `console.log` 末尾最多 `4 KiB` 中的最后 8 行（`from_utf8_lossy` 容错），返回 `Error::Exited { exit, log_tail }`。
3. 依次 `PUT /machine-config`、`/boot-source`、`/drives/rootfs`、`/vsock`。`guest_cid` 固定为 3，因为每台 VM 都有自己的 vsock UDS。

### 5.4 `http.rs` 与 `vsock.rs`

- **`http.rs`**：发一次请求、读一次响应。只有请求带 body 时才发 `Content-Type` 和 `Content-Length`；响应总大小上限 64 KiB，按 `Content-Length` 精确读取 body。非 2xx 也返回 `Ok`，报文畸形、截断或超限时返回 `InvalidData`。`fault_message` 只在 `api.rs` 的 `call` 里解析。
- **`vsock.rs`**：发 `CONNECT <port>\n`，然后**逐字节**读回复行（最长 32 字节），避免缓冲把后面的 Guest 数据一起读走。读到 EOF 返回 `ConnectionRefused`（Guest 还没 listen，可以重试）；回复格式不对返回 `InvalidData`。

### 5.5 `Sandbox` 与 `guest`（yl-shim）

- **`Sandbox<V>` 的字段顺序是 `vm` 在前、`files` 在后**，drop 时先杀 VM，再删磁盘和目录。`create` 会先构造 `Files`，所以 `hv.create` 失败或被取消时，已经克隆的磁盘也会被删掉。
- **`delete(self)` 要求 VM 已经是 `Exited` 状态**，删除文件时的错误会返回给调用方；直接 drop 则是尽力清理，不报错。`Logs::Keep` 时保留 `run_dir`（里面有 `console.log`）。
- **`guest::wait_ready` 会一直重试，直到 VM 不再是 `Running`**。单次探测有 1 秒上限，这只是为了让卡住的那一次能重试；总的截止时间仍然由调用方决定（S6）。

---

## 六、错误怎么传上去

| `Error` | 典型原因 | ttrpc 状态码（M1.2） |
| :--- | :--- | :--- |
| `InvalidState` | 对 Paused 的 VM 调 start、对已退出的 VM 调 pause | `FAILED_PRECONDITION` |
| `Api` | Firecracker 返回 4xx，原样保留 `fault_message` | `INTERNAL` |
| `Exited` | create 过程中进程崩溃，附带 `log_tail` | `INTERNAL` |
| `Io`，且是 `ConnectionRefused` | Guest 还没 listen | `UNAVAILABLE`（可以重试） |
| `Io`，其他情况 | spawn 失败、socket 错误、路径不是 UTF-8 | `INTERNAL` |

---

## 七、测试（只保留高信号的）

| 位置 | 覆盖 |
| :--- | :--- |
| `state.rs` 单测 | 迁移表：合法迁移切换状态，非法迁移返回 `InvalidState` 且不调用 VMM，VMM 调用失败时状态不变；进程退出会覆盖进行中的迁移；多个 `wait` 同时被唤醒；`Exited` 是终态 |
| `tests/lifecycle.rs`（用 python 写的假 Firecracker） | create 的请求顺序；start、pause、resume 对应的请求；kill 后 `wait` 返回 `signal = 9`、进程被回收、socket 被删、之后的 pause 返回 `InvalidState`；Guest reboot 时 `wait` 返回 `code = 0`；某一步返回 400 时得到 `Error::Api` 且进程被杀；create 被取消时进程被杀；进程提前退出时得到 `Error::Exited`，带退出码和日志末尾 |
| `process.rs`、`driver.rs` 单测 | `read_log_tail_sync` 非 UTF-8 容错与 4 KiB 尾部截断；`remove_if_exists` 忽略 `NotFound` 且传播目录等真实错误；`wait_ready` 遇永久 API 错误快速失败 |
| `http.rs`、`vsock.rs` 单测 | 报文解析的各种异常；握手成功且不多读后续字节；EOF 时返回 `ConnectionRefused` |

真机验收：`make lima-smoke-m1` 让一个沙箱完整走一遍 `create → start → pause → resume → ping → kill → wait → delete`。

---

## 八、后续里程碑落在哪里（都不需要改 Trait 的形状）

| 里程碑 | 落点 | Trait 是否变化 |
| :--- | :--- | :--- |
| M1.2 接 Task RPC | `TaskService` 持有 `Arc<Sandbox<FirecrackerVm>>`，按第二节的表逐个映射；`wait()` 驱动 `TaskExit` 事件上报 | 不变 |
| M1.2 优雅关机 | `Kill(SIGTERM)` 时：guest 发 `Shutdown`，yld 执行 `sync` 和 `reboot`，等待 `vm.wait()`，超时后再 `vm.kill()`，都在 `Sandbox` 层实现 | 不变 |
| M1.2 Jailer | 只改 `FirecrackerDriver` 的构造和 `process.rs` 的 spawn。chroot 里的路径固定（如 `/rootfs.ext4`、`/v.sock`），保证快照恢复时路径一致 | 不变 |
| M1.3 网络 | `VmSpec` 加 `net: Option<NetIf>` 字段，`create` 多一步 `PUT /network-interfaces/eth0` | 不变 |
| M2 快照 | `Vm::snapshot(&Snapshot, SnapshotKind)`，要求状态是 Paused。`Snapshot { state, mem: MemBackend::{File, Uffd} }`；增量快照需要启动时打开脏页跟踪，`VmSpec` 会多一个字段 | 新增方法 |
| M2 恢复 | `Hypervisor::restore(&RestoreSpec)` 返回 Created 状态的 VM（内部用 `resume_vm=false` 加载快照），`start` 时做 resume，然后 guest 执行 `PostRestore` | 新增方法 |
| M5 自研 VMM | 新增 `rust_vmm/` 目录，复用 `Lifecycle`；shim 在入口处按配置 `match` 一次 | 新增实现 |
