# `crates/yl-cow` 详细设计：写时复制磁盘与快照存储引擎

> **所属仓库路径**：`crates/yl-cow/`  
> **当前范围**：M1.1（XFS `ioctl(FICLONE)` 原子零拷贝根盘派生与回收）  
> **演进目标**：M2（`FOLLOW` 父卷页缓存复用 + `userfaultfd` 按需缺页 + 增量脏页快照树）  
> **关联文档**：[M1.1 设计总览](README.md) · [总体架构（v2.0）](../architecture.md)

---

## 一、架构定位与双层文件系统原理

Yuling 的沙箱根盘采用 **「宿主机 XFS（`reflink=1`）+ Guest 内部 `ext4`」** 两层正交设计：

```text
Guest MicroVM 内部:   /  (ext4 文件系统，由 virtio-blk 挂载)
                               ▲
                     rootfs.ext4（宿主机视角下的单个普通文件）
                               ▲
宿主机 /var/lib/yuling: XFS (reflink=1, crc=1) ── ioctl(FICLONE) 共享物理 Extent
```

1. **宿主机层必须支持 Reflink（XFS `reflink=1`）**：
   - 派生新沙箱时对模板 `rootfs.ext4` 执行 Linux `ioctl(dst_fd, FICLONE, src_fd)`，仅复制 B-tree extent 元数据引用，零数据块拷贝，耗时通常 `<1ms`；
   - 沙箱内写入仅对脏块触发底层写时复制（CoW），同一节点并发 `50–2000` 沙箱共享同一份只读基线物理块。
2. **Guest 镜像层采用 `ext4`**：
   - 最小镜像体积可低至 `16–32 MiB`（对比新版 `mkfs.xfs` 最低 `300 MiB` 限制）；
   - `mkfs.ext4 -d <dir>` 支持免 root、免 `mount -o loop` 离线构建；
   - Firecracker 极简内核原生内置 `ext4`，无需额外编译 XFS 驱动。

---

## 二、模块划分与依赖约束

`crates/yl-cow` 是纯库 crate，保持极简依赖：
- **依赖**：仅 `libc`（Linux `ioctl` 与 `O_NOFOLLOW`/`O_CLOEXEC` 常量）；**零 async runtime 依赖**（同步阻塞调用耗时 `<1ms`，上层按需同步调用或 `spawn_blocking`）。
- **模块布局**：
  ```text
  crates/yl-cow/
  ├── Cargo.toml
  ├── src/
  │   ├── lib.rs        # 导出 CowStore, ClonedDisk, CowError
  │   ├── error.rs      # 结构化错误枚举（Error + Display + Send + Sync + 'static）
  │   └── reflink.rs    # 平台隔离的原子 FICLONE 实现 (#[cfg(target_os = "linux")])
  └── tests/
      └── cow_clone.rs  # 路径边界、冲突保护与错误分类集成测试
  ```

---

## 三、公共 API 契约

遵循 `rust-best-practices`：强类型、无 `bool` 参数、无静默降级、资源清理显式可检错。

```rust
/// Anchored CoW storage root expected to live on an XFS (reflink=1) mount.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CowStore {
    root: PathBuf,
}

impl CowStore {
    /// Creates a store rooted at `root` (does not perform I/O).
    #[must_use]
    pub fn new(root: impl Into<PathBuf>) -> Self;

    /// Returns the configured root directory.
    #[must_use]
    pub fn root(&self) -> &Path;

    /// Derives a writable sandbox rootfs at `dst` from a read-only `template`
    /// using an atomic `ioctl(FICLONE)` reflink clone.
    ///
    /// Never silently falls back to a full byte copy when reflink is unsupported.
    pub fn clone_disk(
        &self,
        template: impl AsRef<Path>,
        dst: impl AsRef<Path>,
    ) -> Result<ClonedDisk, CowError>;

    /// Convenience helper resolving `sandboxes/<sandbox_id>/rootfs.ext4` under `root`.
    pub fn clone_sandbox_rootfs(
        &self,
        template: impl AsRef<Path>,
        sandbox_id: &SandboxId,
    ) -> Result<ClonedDisk, CowError>;
}

/// Handle representing a cloned writable disk image on the CoW volume.
#[derive(Debug)]
pub struct ClonedDisk {
    path: PathBuf,
}

impl ClonedDisk {
    /// Path to the writable cloned disk file.
    #[must_use]
    pub fn path(&self) -> &Path;

    /// Removes the cloned disk file and reports any filesystem error to the caller.
    pub fn remove(self) -> Result<(), CowError>;
}
```

### 错误模型（`CowError`）

```rust
#[must_use]
#[derive(Debug)]
#[non_exhaustive]
pub enum CowError {
    /// Destination path already exists (prevents accidental overwrite of a live VM disk).
    AlreadyExists { path: PathBuf },
    /// Underlying filesystem does not support reflink (`EOPNOTSUPP`, `EINVAL`)
    /// or source and destination reside on different filesystems (`EXDEV`).
    ReflinkUnsupported {
        src: PathBuf,
        dst: PathBuf,
        source: io::Error,
    },
    /// Operation is unsupported on this host OS (non-Linux build).
    UnsupportedPlatform,
    /// Path escapes the configured store root or contains invalid components.
    InvalidPath { path: PathBuf, reason: &'static str },
    /// Underlying filesystem I/O error.
    Io {
        op: &'static str,
        path: PathBuf,
        source: io::Error,
    },
}
```

> [!IMPORTANT]
> **红线：绝不静默退化为全量拷贝**。若 `ioctl(FICLONE)` 返回 `EOPNOTSUPP`、`EINVAL` 或 `EXDEV`，必须向上返回 `CowError::ReflinkUnsupported`，避免生产节点因误挂载 `ext4`/`tmpfs` 导致百毫秒启动退化成数秒 I/O 风暴。

---

## 四、原子 `FICLONE` 派生流程与安全细节

```mermaid
flowchart LR
    A["校验 dst 不存在 & 路径在 root 内"] --> B["打开只读 template\n(O_RDONLY | O_NOFOLLOW | O_CLOEXEC)"]
    B --> C["在 dst 同目录创建临时文件\n.rootfs.tmp-<pid>-<seq>\n(O_RDWR | O_CREAT | O_EXCL | 0660)"]
    C --> D["ioctl(tmp_fd, FICLONE, src_fd)\n0x4004_9409"]
    D -->|失败| E["DropGuard 删除临时文件\n按 errno 映射 ReflinkUnsupported / Io"]
    D -->|成功| F["hardlink / rename_noreplace\n提交为最终 dst 路径"]
    F -->|成功| G["解除 DropGuard\n返回 ClonedDisk"]
```

### 关键内核与跨平台细节

1. **避免中途崩溃遗留半成品**：
   - 先在同一父目录创建带唯一后缀的临时文件（`create_new(true)` + `O_NOFOLLOW | O_CLOEXEC`），绑定局部变量 `TempFileGuard`；
   - `ioctl(FICLONE)` 成功后通过 `link(tmp, dst)` + `unlink(tmp)` 实现**无覆盖原子发布**（若 `dst` 在并发下已被抢先创建，`link` 返回 `EEXIST` 并自动清理临时文件，不会覆盖正在运行的 VM 磁盘！）。
2. **`musl` 与 `glibc` 的 `ioctl` 签名差异**：
   - 沿用 [probe.rs](../../crates/yl-shim/src/probe.rs) 已验证的兼容写法：
     ```rust
     #[cfg(target_env = "musl")]
     type IoctlCmd = libc::c_int;
     #[cfg(not(target_env = "musl"))]
     type IoctlCmd = libc::c_ulong;
     const FICLONE_IOCTL: u32 = 0x4004_9409; // _IOW(0x94, 9, int)
     ```
3. **权限与属组继承**：
   - `/var/lib/yuling/sandboxes/` 已在 Lima 底座配置 `SGID (2775, sandbox:kvm)`；新创建的可写磁盘设为 `0o660`，保证 `sandbox` 用户与 `kvm` 组可读写，非组用户不可访问。
4. **模板路径防篡改**：
   - 打开模板文件仅请求 `O_RDONLY | O_NOFOLLOW | O_CLOEXEC`，防止符号链接逃逸，且与只读 `0444` 模板完全兼容。

---

## 五、测试与验收策略

| 测试层级 | 验证内容 | 执行环境 |
| :--- | :--- | :--- |
| **跨平台单元测试** | 路径逃逸/非法路径校验、`AlreadyExists` 防覆盖逻辑、非 Linux 返回 `UnsupportedPlatform`、`Send + Sync` 编译期断言 | `cargo test`（macOS / Linux） |
| **真机 XFS 集成验证** | 在 `/var/lib/yuling` 对 32 MiB `rootfs.ext4` 派生副本：<br>1. 克隆耗时 `<5ms`；<br>2. 写入副本首扇区后，模板原文件校验和不变（CoW 隔离）；<br>3. `ClonedDisk::remove()` 后无残留文件及临时文件 | Lima `yuling-dev`（`make lima-smoke-m1`） |

---

## 六、向 M2 的平滑演进接口

M1.1 仅实现 `CowStore::clone_disk` 即可满足单机冷启动闭环；M2 在同一 crate 内增量扩展，不破坏 M1.1 公共契约：
- **页缓存复用（类 `CubeCoW FOLLOW`）**：对只读模板保留共享基线 fd / mmap，结合 `UFFD_FEATURE_MINOR_SHMEM` 消除新 `inode` 冷读；
- **增量脏页快照树**：新增 `SnapshotTree` 与 `DiskDelta`，支持 `Pause / Resume / Fork / Rollback`；
- **`containerd` Snapshotter 适配**：上层 `ylet` / `yl-shim` 直接复用 `CowStore` 原语。
