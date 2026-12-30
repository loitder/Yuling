# `yld` — Yuling MicroVM Guest PID 1 守护进程

> 运行在每个 MicroVM 内部的极简静态 Rust PID 1 客体进程（`musl` 静态链接，`~530 KiB`，常驻 `<2 MiB`，零 `tokio` / 零 GC 脏页）。  
> **关联文档**：[yld 详细设计](../../docs/design/yld.md) · [M1.1 设计总览](../../docs/design/README.md) · [总体架构（v2.0）](../../docs/architecture.md)

---

## 一、为什么 MicroVM 需要专用的 PID 1 进程？

在 Linux 内核完成硬件初始化并挂载根文件系统（`rootfs.ext4`）后，会以 **PID 1** 启动用户态第一个进程（由内核参数 `init=...` 指定）。与宿主机上的 `systemd` 不同，MicroVM 沙箱的 PID 1 需要同时满足四个核心要求：

1. **零额外启动耗时与极小内存开销**：毫秒级启动，不引入庞大动态库或后台 GC 脏页（支撑后续 M2 毫秒级快照恢复与增量脏页追踪）。
2. **履行 Linux PID 1 的内核职责**：必须持续回收孤儿进程（`waitpid(-1, WNOHANG)`），防止僵尸进程耗尽 PID；同时绝不能意外退出，否则内核会直接 `kernel panic`。
3. **带外通信不依赖 Guest 网络栈**：监听 `AF_VSOCK :9000`（`virtio-vsock`），即使沙箱内用户误删路由表、改坏防火墙或运行 `dockerd`，宿主机依然可以稳定下发指令与强杀进程树。
4. **跨 VMM / 跨架构 / 跨发行版通用**：不绑定特定 Linux 发行版或虚拟化引擎（Firecracker / Cloud-Hypervisor / QEMU / 自研 `rust-vmm` 均可直接复用）。

---

## 二、标准 PID 1 启动与运行流程

```mermaid
flowchart TD
    K["Linux Kernel 启动完成\n挂载 rootfs.ext4 (virtio-blk)"] --> E["execve init (yld, PID=1)"]
    E --> B1["1. 边界校验\nverify_pid1_root(): pid == 1 && euid == 0"]
    B1 --> B2["2. 幂等挂载伪文件系统\n/proc -> /sys -> /dev -> /dev/pts -> /run -> /tmp -> /sys/fs/cgroup"]
    B2 --> B3["3. 串口控制台兜底\n若 fd 2 未打开则绑定 /dev/console 到 fd 0/1/2"]
    B3 --> V["4. 开启带外监听\nAF_VSOCK SOCK_STREAM :9000 (VMADDR_CID_ANY)"]
    V --> L["输出就绪日志至串口\nyld 0.1.0 ready on vsock port 9000"]
    L --> LOOP["5. 常驻事件循环\nreap_orphans() + poll(100ms) + accept4(SOCK_CLOEXEC)"]
    LOOP -->|"超时 / EINTR"| LOOP
    LOOP -->|"宿主机新连接"| TH["spawn OS 线程\n设置读写超时 -> session::serve_stream()"]
    TH --> LOOP
```

### 各步骤关键设计原理

1. **PID 1 + Root 安全边界（`init::verify_pid1_root`）**
   - 启动即检查 `getpid() == 1 && geteuid() == 0`，防止开发者误在宿主机直接运行 `yld` 污染宿主机挂载表。
2. **伪文件系统按序幂等挂载（`init::mount_pseudo_filesystems`）**
   - **严格顺序依赖**：`/dev` 必须在 `/dev/pts` 之前挂载；`/sys` 必须在 `/sys/fs/cgroup` 之前挂载。
   - **幂等容忍 `EBUSY`**：启用 `CONFIG_DEVTMPFS_MOUNT=y` 的内核在进入用户态前就会自动挂好 `/dev`，再次调用 `mount(2)` 返回 `EBUSY` 属于正常现象，直接跳过。
   - **分级失败策略**：
     - `Required`（`/proc`、`/sys`、`/dev`、`/run`、`/tmp`）：系统强依赖，失败立刻报错中止，通过串口暴露镜像问题；
     - `BestEffort`（`/dev/pts`、`/sys/fs/cgroup`）：用于 M1.2 PTY 与单命令 cgroup2 隔离，极简内核未开启时仅打告警，不阻塞沙箱启动。
3. **串口控制台兜底（`init::attach_console_if_detached`）**
   - 若内核未开启 `DEVTMPFS_MOUNT` 或串口参数不匹配，内核启动 PID 1 时 fd `0/1/2` 可能未打开；挂好 `/dev` 后检测并兜底绑定 `/dev/console`（详见第三节）。
4. **带外 `AF_VSOCK` 监听与防泄漏（`vsock::VsockListener`）**
   - 使用 `VMADDR_CID_ANY` 监听端口 `9000`，无需硬编码 Guest CID；
   - 监听 fd 设 `SOCK_CLOEXEC | SOCK_NONBLOCK`，新连接通过 `accept4(..., SOCK_CLOEXEC)` 原子打标，避免后续派生用户命令子进程时意外继承控制面套接字。
5. **孤儿进程回收与并发连接（`daemon::run`）**
   - 主循环 `poll` 超时设为 `100ms`（并容忍 `SIGCHLD` 导致的 `EINTR`），确保即使没有新连接也能周期性执行 `waitpid(-1, WNOHANG)` 回收孤儿；
   - 宿主机每次操作发起一条独立 `vsock` 流，由独立 OS 线程配合 `10s` 读写超时处理，天然支持并发多路复用，零 `tokio` 运行时开销。

---

## 三、核心内核原理解析

### 3.1 `mount_pseudo_filesystems()`：VFS 如何“激活”静态根盘

内核将控制权交给 PID 1 时，系统只挂了 `/`（静态 `rootfs.ext4`），里面的 `/proc`、`/sys`、`/dev`、`/run`、`/tmp` 都是普通空目录。`mount_pseudo_filesystems()` 通过 `mount(2)` 系统调用，利用 Linux **VFS（虚拟文件系统）** 把各个纯内存/内核驱动实例“嫁接”到目录树上：

```text
【挂载前：只有静态 rootfs.ext4 这一棵树】
/  (ext4 驱动，数据在 virtio-blk 磁盘文件里)
├── sbin/init (yld)
├── proc/     <-- ext4 里的普通空目录
├── sys/      <-- ext4 里的普通空目录
├── dev/      <-- ext4 里的普通空目录
└── tmp/      <-- ext4 里的普通空目录

        ↓  依次执行 libc::mount(source, target, fstype, flags, data)

【挂载后：VFS 给挂载点打上 DCACHE_MOUNTED 标记并路由到内核驱动】
/  (ext4 驱动)
├── proc/  ═══[VFS 跳转]═══▶  procfs 超级块（读 /proc/1/status 现场拼接内核进程表）
├── sys/   ═══[VFS 跳转]═══▶  sysfs 超级块（映射内核设备树）
│   └── fs/cgroup ══[二次嫁接]══▶ cgroup2 超级块（写 cgroup.kill=1 精准强杀整棵进程树）
├── dev/   ═══[VFS 跳转]═══▶  devtmpfs 超级块（内核自动呈现 /dev/null, /dev/console 等）
│   └── pts       ══[二次嫁接]══▶ devpts 超级块（动态分配 /dev/pts/N 伪终端）
└── tmp/   ═══[VFS 跳转]═══▶  tmpfs 超级块（直接用内核 Page Cache 内存存临时文件）
```

**内核处理 `mount(2)` 的 4 个步骤：**
1. **解析挂载点**：VFS 定位 `target` 目录项（`dentry`），不存在则报 `ENOENT`（因此挂载前先 `create_dir_all`）。
2. **查找文件系统驱动**：按 `fstype` 在内核驱动表中匹配（如 `CONFIG_PROC_FS=y` 注册的 `"proc"`），未编进内核则报 `ENODEV`。
3. **构造虚拟超级块（`super_block`）**：伪文件系统完全不碰物理磁盘，直接在内核内存中创建虚拟 `super_block` 并挂载 `open` / `read` / `write` 回调函数。
4. **登记挂载哈希表**：在 `mount_hashtable` 中记录 `(父挂载, target dentry) → 新实例`，并标记 `DCACHE_MOUNTED`；之后访问该路径即自动绕开底层 `ext4`，直达对应内核子系统。

**各挂载点职责与安全标志（`flags`）：**

| 挂载点 | 类型 | 作用 | 安全标志与说明 |
| :--- | :--- | :--- | :--- |
| `/proc` | `proc` | 暴露内核进程与资源视图（`ps`、`/proc/self/*`、运行时内存/线程查询） | `MS_NOSUID \| MS_NOEXEC \| MS_NODEV` |
| `/sys` | `sysfs` | 暴露内核设备树与子系统入口（`/sys/class/ptp`、`/sys/fs/cgroup`） | `MS_NOSUID \| MS_NOEXEC \| MS_NODEV` |
| `/dev` | `devtmpfs` | 内核自动维护设备节点（`/dev/null`、`/dev/urandom`、`/dev/console`） | `MS_NOSUID`（保留设备节点能力；容忍 `EBUSY` 兼容 `CONFIG_DEVTMPFS_MOUNT=y`） |
| `/dev/pts` | `devpts` | 为 M1.2 PTY 终端分配 `/dev/pts/N` 从设备（须在 `/dev` 后挂载） | `MS_NOSUID \| MS_NOEXEC`（`BestEffort`） |
| `/run`、`/tmp` | `tmpfs` | 纯内存临时目录，避免触发 `ext4` 磁盘 CoW 写脏，兼容只读根盘 | `MS_NOSUID \| MS_NODEV`（`/tmp` 设为 `1777` sticky bit） |
| `/sys/fs/cgroup` | `cgroup2` | 为 M1.2 单命令独立进程树超时强杀提供控制组根（须在 `/sys` 后挂载） | `MS_NOSUID \| MS_NOEXEC \| MS_NODEV`（`BestEffort`） |

> 挂载标志含义：`MS_NOSUID` 禁用 SUID/SGID 防提权；`MS_NOEXEC` 禁止直接执行该目录下文件；`MS_NODEV` 禁止把特殊节点当作硬件设备打开（仅 `/dev` 开放）。

### 3.2 `attach_console_if_detached()`：为什么必须兜底 fd `0/1/2`

Linux 内核（`init/main.c`）在执行 `/sbin/init` 前会尝试打开 `/dev/console` 并绑定为 PID 1 的 fd `0/1/2`。若镜像未提前创建字符设备 `/dev/console` 且内核未开启 `CONFIG_DEVTMPFS_MOUNT=y`（或串口参数与内核驱动不匹配），内核会打印 `Warning: unable to open an initial console.` 并**带着未打开的 fd `0/1/2` 直接启动 PID 1**。

若不做兜底会导致两类问题：
1. **排障日志全丢**：`yld` 的 `eprintln!` 全因 `EBADF` 静默失败，宿主机 `console.log` 一片空白；
2. **更隐蔽的 fd 错位污染**：Linux 分配新 fd 永远取**最小空闲编号**。若 `0/1/2` 空着，后续 `socket(AF_VSOCK, ...)` 会拿到 `fd = 0`，`accept4` 可能拿到 `fd = 1` / `2`——此时任何一句写向 stdout/stderr 的日志都会直接灌进 `vsock` 协议帧流里导致通信错乱。

因此 `attach_console_if_detached()` 在挂载 `/dev` 之后用 `fcntl(STDERR_FILENO, F_GETFD)` 检测：若 fd `2` 已打开则直接跳过；若未打开，则以 `O_RDWR | O_NOCTTY | O_CLOEXEC` 打开 `/dev/console` 并 `dup2` 至 `0/1/2`（`O_NOCTTY` 防止其成为控制终端产生意外信号）。

### 3.3 `AF_VSOCK`：不依赖网卡的宿主机 ↔ 虚拟机带外通道

`AF_VSOCK` 是 Linux 内核专为**宿主机与虚拟机直连通信**设计的原生 Socket 地址族（与 `AF_INET`、`AF_UNIX` 平级），寻址方式为 `(CID, Port)` 而非 `(IP, Port)`，数据直接走 VirtIO 共享内存环形队列穿越虚拟化边界，完全绕开网卡、IP、路由表与防火墙：

* **`CID`（Context ID）**：`0` 保留、`1` 回环、`2` 固定为宿主机（`VMADDR_CID_HOST`）、`>= 3` 为虚拟机；`yld` 监听时传 `VMADDR_CID_ANY` 表示接收分配给本 VM 的任意 CID；
* **`Port`**：`yld` 固定监听 `9000`（`DEFAULT_VSOCK_PORT`）。

```text
[MicroVM 内部 (Guest)]                            [宿主机 (Host)]
yld 监听 AF_VSOCK :9000                           yl-vmm / yl-shim
       │                                                 ▲
  Linux virtio-vsock 驱动                                 │ 连接普通 UDS: vsock.sock
  (VirtIO 共享内存队列，无 eth0/IP)                        │ 发 "CONNECT 9000\n" -> 收 "OK <port>\n"
       ▼                                                 │
============== KVM / 虚拟化边界 ==============            ▼
              Firecracker 进程  ◀─────────────── 桥接成沙箱专属 Unix Socket
```

Firecracker 在宿主机侧把每个 MicroVM 的 `virtio-vsock` 桥接成该沙箱私有的宿主机 Unix Socket（`<runtime_dir>/vsock.sock`），无需宿主机加载 `vhost_vsock` 模块或争抢全局唯一 CID。使用 `AF_VSOCK` 带来的核心优势：
1. **带外隔离、打不死**：即使沙箱内断网、误删路由或尚未配置 `eth0`，宿主机依然可稳定控管与清理；
2. **0ms 就绪、零网络栈开销**：内核启动即可连通，无需等待网卡/DHCP，且绕过以太网封包与 NAT 查表；
3. **克隆零冲突**：多个快照克隆沙箱即便内部 IP 完全一致，宿主机侧仍按各自的 `vsock.sock` 物理隔离。

---

## 四、代码模块划分

```text
crates/yld/src/
├── main.rs                # 入口层：处理 --version，装配 platform::LinuxPlatform 并启动 daemon::run
├── daemon.rs              # 核心运行层：平台无关的常驻主循环（含 MockPlatform 单测）
├── session.rs             # 协议会话层：与传输解耦的 yl-proto 帧编解码与请求分发（全平台单测）
└── platform/              # 平台抽象与实现层
    ├── mod.rs             # GuestPlatform Trait 抽象 + 按 target_os 导出对应实现
    └── linux/             # Linux 平台实现（仅 target_os = "linux" 编译）
        ├── mod.rs         # LinuxPlatform（实现 GuestPlatform）
        ├── init.rs        # [私有] PID 1 引导：边界校验、伪文件系统挂载、console 兜底、孤儿回收
        └── vsock.rs       # [私有] Linux AF_VSOCK 监听器安全封装（集中收口 socket/poll/accept4 unsafe）
```

通过 `daemon::run<P: GuestPlatform>` 静态分发抽象：
- **生产环境**：零虚表、零堆分配开销，直接单态化为 `LinuxPlatform`；
- **本地开发**：无需启动 Linux VM，在 macOS 直接通过 `cargo test -p yld` 验证完整守护主循环与协议会话契约。

---

## 五、通用性边界与后续演进

### 1. 哪些属于 VMM 侧配置（不属于 `yld`）
内核启动参数（`boot_args`）由底层 VMM 硬件形态决定，统一由 `crates/yl-vmm` 各驱动维护，不耦合进 `yld`：
- **Firecracker（`aarch64` 与 `x86_64`）**：仿真 8250 串口且无虚拟 PCI 总线，使用 `console=ttyS0 quiet loglevel=4 reboot=k panic=1 pci=off init=...`；
- **QEMU / Cloud-Hypervisor**：视机型使用 `ttyAMA0`/`hvc0`，且使用 `virtio-pci` 时不能携带 `pci=off`。

### 2. 面向完整生产沙箱的增量演进
- **独立注入路径**：M1.1 测试模板将 `yld` 放在 `/sbin/init`；后续对接任意用户 OCI 镜像时改放 `/.yuling/yld` 并通过 `init=/.yuling/yld` 启动，避免覆盖镜像原有 init。
- **M1.2（客体执行能力）**：在 `session.rs` 接入并发流式 `Exec`（每命令独立 `cgroup2` 子目录精准超时强杀）、PTY 与分片文件读写。
- **M1.3（网络与系统初始化）**：在 `init::bootstrap` 补齐 `lo` 回环网卡拉起、`sethostname` 与 Guest 网络配置。
- **M2（时间机器钩子）**：落地 `Quiesce`（刷盘、清理悬挂外链）与 `PostRestore`（`/dev/ptp0` 瞬时校时、用户态 PRNG 熵重播）。

---

## 六、本地测试与构建

```bash
# 1. 本地运行平台无关的 daemon 主循环与 session 协议单测（macOS / Linux 均可）
cargo test -p yld

# 2. 交叉编译 ARM64 + x86_64 静态 musl 二进制（dist/linux-{arm64,amd64}/yld）
make build-all

# 3. 安装至 Lima 测试机并重新打包内置 yld 的最小 ext4 模板镜像
make lima-assets
```
