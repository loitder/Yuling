# M1 运行时制品、模板构建与真机冒烟验证设计

> **所属仓库路径**：`hack/lima/` · `Makefile` · `crates/yl-shim/`  
> **当前范围**：M1.1（ARM64 运行时制品拉取、免 root `ext4` 最小模板构建、`yl-shim vm-smoke` 诊断入口与 `make lima-smoke-m1`）  
> **关联文档**：[M1.1 设计总览](README.md) · [yl-cow 设计](yl-cow.md) · [yl-vmm 设计](yl-vmm.md) · [yld 设计](yld.md)

---

## 一、制品清单与固定版本策略

为保证环境可复现、避免上游漂移与重复下载，所有 M1.1 运行时制品统一落盘至 Lima 测试机的 XFS 数据卷 `/var/lib/yuling/`，并采用 **固定版本 + SHA256 校验 + 幂等跳过**：

| 制品 | 目标路径 | 来源与固定策略 | 大小量级 |
| :--- | :--- | :--- | :--- |
| **Firecracker VMM** | `/var/lib/yuling/bin/firecracker` | 官方 GitHub Release `aarch64` 静态二进制（固定版本 `v1.12.0`，校验 SHA256；同包内的 `jailer` 同步放入 `/var/lib/yuling/bin/jailer` 备 M1.2 使用） | `~2.5 MiB` |
| **ARM64 Guest Kernel** | `/var/lib/yuling/kernels/vmlinux-arm64` | Firecracker 官方 CI S3 预编 ARM64 `vmlinux-6.1.128` 未压缩内核（内置 `virtio-blk` / `virtio-net` / `virtio-vsock` / `ext4` / `cgroup2` / `8250 ttyS0`，校验 SHA256） | `~16 MiB` |
| **最小模板 Rootfs** | `/var/lib/yuling/templates/base-m1/rootfs.ext4` | 本机免 root 使用 `mkfs.ext4 -d` 从 `/usr/local/bin/yld` 动态组装，每次 `yld` 变更可快速重打 | `32 MiB`（稀疏） |

> [!NOTE]
> 独立脚本 `hack/lima/setup-m1-assets.sh` 可直接在现有 `yuling-dev` VM 上幂等执行，**无需推倒重建 Lima 虚拟机**；后续若重建 VM，只需执行 `make lima-up && make lima-install && make lima-assets`。

---

## 二、免 Root 最小 `rootfs.ext4` 构建流水线

`hack/lima/setup-m1-assets.sh` 中的模板构造逻辑严格遵循 **免 root、免 `mount -o loop`** 原则（与后续 M3 `yl-builder` 非特权构建理念一致）：

```mermaid
flowchart LR
    A["创建临时 staging 目录"] --> B["创建目录骨架\n/sbin /bin /proc /sys /dev /run /tmp /etc /root /sys/fs/cgroup"]
    B --> C["安装 /usr/local/bin/yld\n-> staging/sbin/init (0755)"]
    C --> D["可选: 安装静态 busybox\n-> staging/bin/busybox + /bin/sh 软链"]
    D --> E["truncate -s 32M tmp.ext4\nmkfs.ext4 -q -F -d staging -L yuling-root tmp.ext4"]
    E --> F["chmod 0444 tmp.ext4\n原子 mv 至 /var/lib/yuling/templates/base-m1/rootfs.ext4"]
```

### 关于是否内置静态 `busybox` 的取舍

| 方案 | 镜像内容 | 优点 | 适用场景 |
| :--- | :--- | :--- | :--- |
| **方案 A（仅 `yld`）** | 仅 `/sbin/init` (`yld`) + 目录骨架 | 绝对极简（有效数据 `<1 MiB`），零外部二进制 | 仅验证 M1.1 `Ping -> Pong` |
| **方案 B（`yld` + 静态 `busybox`，推荐）** | `/sbin/init` (`yld`) + `/bin/busybox`（`sh`/`ls`/`cat`/`sleep`/`ip` 等软链） | 仅多 `~1 MiB`；**M1.2 立即就能测 `Exec /bin/sh -c ...`、超时强杀与文件读写，无需重做模板** | 贯穿 M1.1 → M1.3 全程复用 |

> 若选用方案 B，可通过 Ubuntu `busybox-static` 包提取 `/bin/busybox`（静态链接、零 glibc 依赖），校验 `file` 输出为 `statically linked` 后再打入模板。

---

## 三、`crates/yl-shim` 真机验证入口设计（`vm-smoke`）

在 M1.2 将 `yl-vmm` + `yl-cow` 正式接入 `containerd-shim-v2` `Task` RPC 之前，M1.1 需要在 `crates/yl-shim` 中提供一个干净、无副作用的端到端验证入口：

### 3.1 CLI 子命令形态

在 [crates/yl-shim/src/main.rs](../../crates/yl-shim/src/main.rs) 的运维子命令中新增 `vm-smoke`（不干扰 `containerd` 调用分支）：

```text
containerd-shim-yuling-v2 vm-smoke \
  --data-dir /var/lib/yuling \
  --firecracker /var/lib/yuling/bin/firecracker \
  --kernel /var/lib/yuling/kernels/vmlinux-arm64 \
  --template /var/lib/yuling/templates/base-m1/rootfs.ext4 \
  [--vcpu 1] \
  [--mem-mib 128] \
  [--timeout 5s] \
  [--keep-logs]
```

### 3.2 执行步骤与可观测输出

`vm-smoke` 是 `yl-shim` `Sandbox` 的薄调用方，严格按 containerd 语义走完一个沙箱的生命周期，每一步都由 `--timeout` 秒数单独限时：

1. **生成临时 `SandboxId`**（随机 32 位小写十六进制）；
2. **`Sandbox::create`**：`yl-cow` `FICLONE` 克隆只读模板，再 `FirecrackerDriver::create` 拉起并配置 VMM（`Created`），记录 `create_ms`；
3. **`Sandbox::start`**：`InstanceStart` 后反复 `vm.connect(9000)` + `Ping`，直到 `yld` 回 `Pong { pid: 1 }`（`Running`），记录 `ready_ms`；
4. **暂停与恢复**：`pause` → `resume` → 再 `ping` 一次并校验 Guest 身份不变，记录 `pause_resume_ms`；
5. **`kill` → `wait` → `delete`**：无论前面成功与否都执行；`wait` 返回 `VmExit { signal: 9 }`，`delete` 删除 `sandboxes/<id>` 与 `run/sandboxes/<id>`（`--keep-logs` 时保留后者）；失败时先打印 `console.log` 尾部；
6. **结构化结果输出**：
   ```text
   PASS: MicroVM lifecycle smoke succeeded (sandbox=<id>, yld=0.1.0, pid=1)
     create_ms=7.8  ready_ms=721.7  pause_resume_ms=8.7  shutdown_ms=6.9  exit=signal=9
   ```

### 3.3 顺带验证的关键架构指标
将 `yl-cow` 和 `yl-vmm` 接入 `crates/yl-shim` 后，可在 `make build-all` 时直接检验：
- `containerd-shim-yuling-v2` 双架构静态构建无报错；
- `cargo tree -p yl-shim` 确认依然 **零 `tonic` / `hyper` / `h2` / `reqwest`** 依赖。

---

## 四、`Makefile` 与冒烟脚本编排

在 [Makefile](../../Makefile) 中新增两个独立目标，**完全不改动现有 `make lima-smoke`（M0.5 冒烟）**：

| Makefile 目标 | 对应脚本 / 命令 | 职责 |
| :--- | :--- | :--- |
| `make lima-assets` | `hack/lima/setup-m1-assets.sh` | 在 `yuling-dev` 内幂等下载 `firecracker` + `vmlinux-arm64` 并用最新 `/usr/local/bin/yld` 生成 `base-m1/rootfs.ext4` |
| `make lima-smoke-m1` | `lima-install` → `lima-assets` → `hack/lima/smoke-m1-boot.sh` | 端到端验收：1) 验证 `FICLONE` 写隔离；2) 执行 `containerd-shim-yuling-v2 vm-smoke`（完整生命周期）；3) 检查无残留 `firecracker` 进程、无残留 `sandboxes/*` 与 `run/sandboxes/*` |

---

## 五、常见排障速查（嵌套 KVM / ARM64）

| 故障现象 | 优先排查点 |
| :--- | :--- |
| Firecracker 启动即退出 | 检查 `<runtime_dir>/console.log`；确认 `/dev/kvm` 属组为 `kvm` 且当前 `sandbox` 用户已加入 `kvm` 组 |
| `PUT /boot-source` 成功但 `vsock` 始终超时 | 检查 `<runtime_dir>/console.log`：1) 内核是否 panic（常见原因为 `init=/sbin/init` 缺少执行权限或动态链接库缺失）；2) `yld` 是否打印 `ready on vsock port 9000`；3) 内核是否启用 `CONFIG_VIRTIO_VSOCKETS` |
| `CowError::ReflinkUnsupported` | 检查 `df -T /var/lib/yuling` 是否为 `xfs` 且模板与目标是否同卷（`stat -c %d` 一致） |
| 退出后残留进程 | `Vm::kill()` 或 drop `Vm` 都会由回收任务 `SIGKILL` 并回收 `firecracker`，必要时用 `ps -ef \| grep firecracker` 核验 |
