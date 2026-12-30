# `yl-cow` — Yuling MicroVM 写时复制磁盘与快照存储引擎

> 面向 Yuling MicroVM 的轻量 Rust 写时复制（CoW）磁盘派生与快照存储原语库（仅依赖 `yl-proto` 与 Linux `libc`，零 async runtime 依赖）。  
> **关联文档**：[yl-cow 详细设计](../../docs/design/yl-cow.md) · [M1.1 设计总览](../../docs/design/README.md) · [总体架构（v2.0）](../../docs/architecture.md)

---

## 一、定位与核心设计原则

`yl-cow` 处于宿主机侧 `yl-shim` 与底层本地存储卷（XFS `reflink=1`）之间，承担 **MicroVM 可写根盘 $O(1)$ 零拷贝派生与显式回收**（M1.1），并向 **页缓存复用、`userfaultfd` 按需缺页与增量脏页快照树**（M2）演进。

核心设计原则：

1. **双层正交文件系统（「宿主机 XFS `reflink=1` + Guest 内部 `ext4`」）**：
   - **宿主机层**：必须使用支持 Reflink 的 XFS（`reflink=1, crc=1`），以普通文件粒度通过 `ioctl(FICLONE)` 共享物理 Extent，派生新沙箱耗时 `<1ms` 且初始额外磁盘占用几乎为 `0`；
   - **Guest 镜像层**：采用 `ext4`，最小镜像体积可低至 `16–32 MiB`（对比新版 `mkfs.xfs` 最低 `300 MiB` 限制），支持 `mkfs.ext4 -d <dir>` 免 root、免 `mount -o loop` 离线构建，且 Firecracker 极简内核原生内置 `ext4` 驱动。
2. **红线：绝不静默降级为全量字节拷贝**：若宿主机目录误挂载在 `ext4`/`tmpfs` 或源/目标跨文件系统，必须立刻返回 `CowError::ReflinkUnsupported`，防止百毫秒级冷启动悄然退化为打爆磁盘带宽的 I/O 风暴。
3. **纯同步零异步运行时**：`ioctl(FICLONE)` 为元数据级同步调用（`<1ms`），本 crate 不绑定 `tokio` 或其他异步运行时，上层按需同步调用或放入 `spawn_blocking`。
4. **显式可检错清理**：`ClonedDisk` 不在 `Drop` 中静默吞掉删除错误，而是提供消费自身的 `remove(self) -> Result<(), CowError>` 由上层生命周期管理显式决定是否上报或兜底。

---

## 二、核心内核原理解析

### 2.1 磁盘层 CoW：XFS `reflink` 与 `ioctl(FICLONE)` 原理

普通文件复制（`cp`）需要完整读取源数据块并写入新物理扇区，克隆数 GB 镜像耗时数秒且成倍占用磁盘。XFS 开启 `reflink=1` 后，内部维护两张核心 B+ 树：
- **Extent 映射树（每个文件 `inode` 独立拥有）**：记录「文件逻辑偏移 → 物理磁盘块段（Extent）」的映射；
- **引用计数树（Refcount B-tree，每个 Allocation Group 维护）**：记录每个物理磁盘块段当前被多少个文件共享引用。

#### 1. 克隆瞬间：`ioctl(dst_fd, FICLONE, src_fd)`
调用 `FICLONE`（`0x4004_9409`）时，Linux 内核**不拷贝任何数据字节**，仅执行两步元数据操作：
1. 将模板 `template.ext4` 的 Extent 映射条目复制到新文件 `sandbox/rootfs.ext4` 的映射树中；
2. 在 Refcount B-tree 中将对应物理块的 `refcount` 加 1（标记为共享块）。

```text
克隆完成后（耗时 <1ms，新增物理块占用 ≈ 0）：

template.ext4 (inode A) ──▶ [物理块 100]  [物理块 101]  [物理块 102]
                                ▲             ▲             ▲
                             ref=2         ref=2         ref=2
                                │             │             │
sandbox.ext4  (inode B) ────────┴─────────────┴─────────────┘
```

#### 2. 写入触发写时复制（Copy-on-Write）
宿主机上的普通文件 `sandbox/rootfs.ext4` 由 Firecracker 通过 `virtio-blk` 暴露为 Guest 里的块设备 `/dev/vda`，Guest 在其上挂载 `ext4`。当沙箱内进程修改文件时：
1. Guest `ext4` 驱动将文件写入转换为对 `/dev/vda` 某扇区偏移（对应物理块 `101`）的写请求；
2. Firecracker 收到 `virtio-blk` 写请求，转为对宿主机 `sandbox/rootfs.ext4` 对应偏移的 `pwrite`；
3. 宿主机 XFS 查询 Refcount B-tree，发现块 `101` 的 `refcount > 1`（共享块，禁止原地覆写）；
4. **内核自动触发 CoW**：分配新的空闲物理块 `508` 写入新数据 → 更新 `sandbox.ext4` 的映射指针指向 `508` → 原物理块 `101` 的 `refcount` 减 1，只读模板及其他沙箱毫发无损。

```text
沙箱写入块 101 后：

template.ext4 (inode A) ──▶ [物理块 100]  [物理块 101]  [物理块 102]  (原模板完全不变)
                                ▲                           ▲
                             ref=2                       ref=2
                                │                           │
sandbox.ext4  (inode B) ────────┘         [物理块 508]──────┘
                                           (新分配的脏块)
```

### 2.2 原子发布流程：为什么用 `hard_link + unlink` 而不是 `rename`？

```mermaid
flowchart LR
    A["校验 dst 路径合法\n且目标文件不存在"] --> B["打开只读 template\n(O_RDONLY | O_NOFOLLOW | O_CLOEXEC)"]
    B --> C["同目录创建临时文件\n.rootfs.ext4.tmp-<pid>-<seq>\n(create_new + 0660 + TempFileGuard)"]
    C --> D["ioctl(tmp_fd, FICLONE, src_fd)\n0x4004_9409"]
    D -->|"失败"| E["DropGuard 删除临时文件\n映射 ReflinkUnsupported / Io"]
    D -->|"成功"| F["drop(dst_file)\nhard_link(tmp, dst) + unlink(tmp)"]
    F -->|"EEXIST"| G["DropGuard 删除临时文件\n返回 AlreadyExists"]
    F -->|"成功"| H["解除 DropGuard\n返回 ClonedDisk"]
```

- **防半成品残留**：先在同一父目录下以 `O_CREAT | O_EXCL`（`create_new(true)`）创建带 `<pid>-<seq>` 后缀的临时文件，并由 RAII `TempFileGuard` 守卫；中途任何失败、错误返回或 panic 都会自动清理临时文件。
- **并发防覆盖活磁盘**：POSIX `rename(2)` 会静默覆盖已存在的目标文件；若并发创建同 ID 沙箱，覆盖正在运行的 VM 根盘会直接破坏 Guest 文件系统。改用 `fs::hard_link(&tmp_path, dst)` 后，内核 VFS 会原子检查目标目录项，若已存在则直接返回 `EEXIST`（映射为 `CowError::AlreadyExists`），再由 `TempFileGuard` 清理临时文件；链接成功后立即 `unlink` 临时文件名，实现**原子、无覆盖**发布。

### 2.3 M2 演进原理：Page Cache 冷读陷阱、`FOLLOW` 与 `userfaultfd`

M1.1 跑通冷启动闭环后，M2 将在 `yl-cow` 中引入**时间机器引擎**（`Snapshot / Fork / Rollback`），核心围绕两个深层内核问题展开：

1. **为什么光有 `FICLONE` 仍存在 Page Cache 冷读瓶颈（类 `CubeCoW FOLLOW` 原理）**：
   - **根因**：Linux 内核 Page Cache 按 **`(inode, page_offset)`** 索引，而非按底层物理磁盘块号索引。`FICLONE` 克隆出的 100 个沙箱虽然共享底层物理 Extent，却拥有 **100 个全新 `inode`**——导致每个沙箱首次读只读模板数据时 Page Cache 全空，被迫重复冷读 NVMe 并在宿主机内存中缓存 100 份重复数据。
   - **解法**：为子卷维护极小的**脏块位图（Delta Bitmap）**。读盘时，凡位图为 `0`（未改写块）的请求直接重定向到**父模板的只读 `fd`（同一个父 `inode`）**，所有克隆沙箱共享同一份宿主机热 Page Cache；仅位图为 `1` 的脏块才读克隆文件自身 `fd`。
2. **内存层 CoW 与按需缺页（`userfaultfd` + 增量脏页快照树）**：
   - **按需恢复**：恢复预热快照时，通过 `mmap` + `userfaultfd` 接管 Guest RAM 缺页中断，vCPU 毫秒级恢复运行，访问到哪页再由无 GC 的 Rust 缺页服务线程按需补页（配合热工作集批量预取）；
   - **跨沙箱只读内存页共享（`UFFD_FEATURE_MINOR_SHMEM`）**：若模板 `vm.mem` 已在宿主机 `shmem`/Page Cache 中，多个并发克隆沙箱通过 `UFFDIO_CONTINUE` 直接共享同一份物理只读内存页表映射，仅在写入时由硬件触发 CoW 拆页；
   - **增量脏页快照与异步同步**：借助 `/proc/<pid>/pagemap` 的 `soft-dirty` 位（或 M5 KVM Dirty Ring）仅落盘相对父节点的增量脏页，构建树状快照 DAG；本地 XFS 毫秒级提交即返回 API，后台按脏块位图异步同步至远端共享存储（S3/JuiceFS）。

---

## 三、公开 API 与错误模型

### 核心导出类型（[src/lib.rs](src/lib.rs)）

所有公开类型在编译期通过常量断言保证 `Send + Sync`。

| 类型 / 方法 | 说明 |
| :--- | :--- |
| `CowStore::new(root)` / `root()` | 锚定 CoW 根目录（如 `/var/lib/yuling`），构造期不做 I/O |
| `CowStore::clone_disk(template, dst)` | 校验路径边界与冲突后，通过原子 `ioctl(FICLONE)` 派生可写磁盘 |
| `CowStore::prepare_sandbox_rootfs(template, &sandbox_id)` | 便捷方法，固定派生至 `<root>/sandboxes/<sandbox_id>/rootfs.ext4` |
| `ClonedDisk::path()` | 返回派生出的可写根盘路径，供 `yl-vmm` 挂载为 `virtio-blk` |
| `ClonedDisk::remove(self)` | 显式删除克隆盘并返回 I/O 错误（对 `NotFound` 幂等返回 `Ok(())`） |

### 结构化错误（[src/error.rs](src/error.rs)）

`CowError` 标记 `#[must_use]` 与 `#[non_exhaustive]`，完整实现 `Display` + `std::error::Error`（保留底层 `source`）：

| 变体 | 触发场景 |
| :--- | :--- |
| `AlreadyExists { path }` | 目标磁盘已存在（预检或并发 `hard_link` 返回 `EEXIST`），拒绝覆盖活磁盘 |
| `ReflinkUnsupported { src, dst, source }` | 内核 `FICLONE` 返回 `EOPNOTSUPP`、`EINVAL`、`EXDEV` 或 `ENOTTY` |
| `UnsupportedPlatform` | 非 Linux 宿主平台调用（如 macOS 本机测试） |
| `InvalidPath { path, reason }` | 相对路径、包含 `.`/`..` 遍历段、逃逸 `CowStore::root()` 或缺少父目录/文件名 |
| `Io { op, path, source }` | 其他文件系统打开、建目录、克隆、发布或删除 I/O 失败 |

---

## 四、关键工程与安全细节

1. **路径逃逸与遍历校验（`validate_destination`）**：要求 `root` 与 `dst` 均为绝对路径，拒绝任何 `Component::ParentDir`（`..`）或 `Component::CurDir`（`.`），并强制 `dst.starts_with(root) && dst != root`。
2. **防符号链接劫持与句柄泄漏**：打开只读模板与创建临时文件统一附加 `O_NOFOLLOW | O_CLOEXEC`，防止通过符号链接越权读写，同时避免子进程（如 Firecracker）继承多余 fd。
3. **权限与属组继承**：宿主机 `/var/lib/yuling/sandboxes/` 配置为 `SGID (2775, sandbox:kvm)`；新克隆的可写磁盘模式设为 `0o660`，保证 `sandbox` 用户与 `kvm` 组可读写，隔离无关用户；模板文件仅以只读打开，完全兼容 `0444` 只读模板。
4. **`musl` 与 `glibc` 的 `ioctl` 签名兼容**：Linux `FICLONE` 命令码为 `0x4004_9409`（`_IOW(0x94, 9, int)`），但 `musl` 的 `libc::ioctl` 第二个参数类型为 `c_int`，`glibc` 为 `c_ulong`。代码中通过 `#[cfg(target_env = "musl")]` 条件类型别名兼容双工具链静态构建（[src/reflink.rs](src/reflink.rs)）。

---

## 五、代码模块划分与上层集成

```text
crates/yl-cow/
├── Cargo.toml             # 仅依赖 yl-proto 与 Linux libc（零 async runtime）
├── src/
│   ├── lib.rs             # 导出 CowStore / ClonedDisk / CowError + 编译期 Send/Sync 断言
│   ├── error.rs           # 结构化 CowError 枚举与 Error/Display 实现
│   └── reflink.rs         # 路径边界校验 + #[cfg(target_os = "linux")] 原子 FICLONE 实现
└── tests/
    └── cow_clone.rs       # 路径逃逸、已有磁盘防覆盖、非 Linux 平台报错集成测试
```

### 在 `yl-shim` 中的生命周期协同（[crates/yl-shim/src/sandbox.rs](../yl-shim/src/sandbox.rs)）

`Sandbox<V>` 将 `yl-cow` 的 `ClonedDisk` 与 `yl-vmm` 的 `Vm` 组合成单沙箱运行时聚合：
- **Cancel-Safe 创建**：`Sandbox::create` 先调用 `CowStore::prepare_sandbox_rootfs` 拿到 `ClonedDisk`，在 `hv.create(&spec).await` **之前**立刻交由 `Files` 结构体接管所有权；若 VMM 拉起失败或异步 future 被超时取消，`Files::drop` 会自动清理派生磁盘与目录，杜绝孤儿磁盘泄漏。
- **确定性 Drop 顺序**：`Sandbox` 结构体严格按 `vm` 在前、`files` 在后声明，利用 Rust 字段按声明顺序 `Drop` 的语义，保证任何退出路径下都**先终止 MicroVM 进程，再删除其占用的根盘文件**；正常销毁则通过 `Sandbox::delete` 显式调用 `ClonedDisk::remove()` 上报清理错误。

---

## 六、使用示例

```rust
use yl_cow::{CowError, CowStore};
use yl_proto::SandboxId;

fn prepare_disk(sandbox_id: &SandboxId) -> Result<(), CowError> {
    let store = CowStore::new("/var/lib/yuling");

    // 原子 FICLONE 派生至 /var/lib/yuling/sandboxes/<sandbox_id>/rootfs.ext4
    let disk = store.prepare_sandbox_rootfs(
        "/var/lib/yuling/templates/base-m1/rootfs.ext4",
        sandbox_id,
    )?;

    println!("cloned writable rootfs at {}", disk.path().display());

    // MicroVM 退出后显式回收克隆盘
    disk.remove()?;
    Ok(())
}
```

---

## 七、测试与验证

| 验证层级 | 覆盖要点 | 执行命令 |
| :--- | :--- | :--- |
| **本地跨平台测试** | 路径逃逸/遍历拒绝、已有磁盘防覆盖（原字节不变）、非 Linux 返回 `UnsupportedPlatform`、`Send + Sync` 断言 | `cargo test -p yl-cow` |
| **文档与三目标检查** | rustdoc 校验 + macOS / `aarch64-musl` / `x86_64-musl` 全量 `clippy -D warnings` | `cargo doc --no-deps -p yl-cow` & `make check` |
| **Lima XFS 真机冒烟** | 在 `/var/lib/yuling`（XFS `reflink=1`）上跑通 `FICLONE` 派生 + Firecracker 启动 + `yld` 通信 + 退出后 `sandboxes/*` 零残留验证 | `make lima-smoke-m1` |
