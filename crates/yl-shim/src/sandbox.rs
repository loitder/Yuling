//! Per-sandbox runtime aggregate: the CoW rootfs plus the MicroVM, driven through the
//! containerd task lifecycle (`create -> start -> pause/resume -> kill -> wait -> delete`).

use crate::config::DataLayout;
use crate::guest::{self, GuestInfo};
use anyhow::{Context, Result, bail};
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use yl_cow::{ClonedDisk, CowStore};
use yl_proto::SandboxId;
use yl_vmm::{DEFAULT_BOOT_ARGS, Hypervisor, Vm, VmExit, VmSpec, VmState};

/// What to create: identity, template, kernel and VM size.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CreateRequest {
    /// Sandbox identifier shared by every layer (task ID, VMM ID, directory names).
    pub id: SandboxId,
    /// Read-only rootfs template to clone.
    pub template: PathBuf,
    /// Uncompressed guest kernel image.
    pub kernel: PathBuf,
    /// Number of guest vCPUs.
    pub vcpus: u8,
    /// Guest memory in MiB.
    pub mem_mib: u32,
    /// Whether the runtime directory (with `console.log`) outlives the sandbox.
    pub logs: Logs,
}

/// Retention policy for a sandbox's runtime directory.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Logs {
    /// Remove it together with the sandbox.
    #[default]
    Remove,
    /// Keep it for post-mortem diagnostics.
    Keep,
}

/// One sandbox: owns its VM and its on-disk state.
///
/// Dropping a `Sandbox` kills the VM and removes its files (best effort); [`Sandbox::delete`]
/// is the explicit, error-reporting variant once the VM has exited.
#[derive(Debug)]
pub struct Sandbox<V> {
    id: SandboxId,
    // Field order is drop order: stop the VM before removing the files it uses.
    vm: V,
    files: Files,
}

impl<V: Vm> Sandbox<V> {
    /// Clones the rootfs and creates the VM; the sandbox is [`VmState::Created`].
    ///
    /// Cancel-safe: on failure or drop, everything created so far is removed.
    ///
    /// # Errors
    ///
    /// Fails if the rootfs clone or VM creation fails.
    pub async fn create<H>(hv: &H, layout: &DataLayout, req: CreateRequest) -> Result<Self>
    where
        H: Hypervisor<Vm = V>,
    {
        let disk = CowStore::new(layout.root())
            .prepare_sandbox_rootfs(&req.template, &req.id)
            .context("clone rootfs template")?;
        let rootfs = disk.path().to_path_buf();
        // Take ownership of the clone before the next `.await`: if VM creation fails or this
        // future is dropped, `files` is dropped too and removes the disk and directories.
        let files = Files {
            sandbox_dir: rootfs.parent().map(Path::to_path_buf),
            disk: Some(disk),
            run_dir: layout.sandbox_run_dir(&req.id),
            logs: req.logs,
        };
        // The sandbox ID doubles as the VMM instance ID (S1: one ID across every layer).
        let spec = VmSpec {
            id: req.id.to_string(),
            vcpus: req.vcpus,
            mem_mib: req.mem_mib,
            kernel: req.kernel,
            boot_args: DEFAULT_BOOT_ARGS.to_owned(),
            rootfs,
            run_dir: files.run_dir.clone(),
        };
        let vm = hv.create(&spec).await.context("create vm")?;
        Ok(Self {
            id: req.id,
            vm,
            files,
        })
    }

    /// Sandbox identifier.
    #[must_use]
    pub fn id(&self) -> &SandboxId {
        &self.id
    }

    /// Current lifecycle state; maps one-to-one onto the containerd task status.
    #[must_use]
    pub fn state(&self) -> VmState {
        self.vm.state()
    }

    /// Host PID of the VMM process.
    #[must_use]
    pub fn pid(&self) -> Option<u32> {
        self.vm.pid()
    }

    /// Guest serial output and VMM errors.
    #[must_use]
    pub fn console_log(&self) -> &Path {
        self.vm.console_log()
    }

    /// Starts the VM and waits until `yld` answers; bound it with `tokio::time::timeout`.
    ///
    /// # Errors
    ///
    /// Fails if the VM cannot start or exits before the guest is ready.
    pub async fn start(&self) -> Result<GuestInfo> {
        self.vm.start().await.context("start vm")?;
        // `Running` only means vCPUs run; the sandbox is usable once `yld` answers.
        guest::wait_ready(&self.vm).await
    }

    /// Pings `yld` once.
    ///
    /// # Errors
    ///
    /// See [`guest::ping`].
    pub async fn ping(&self) -> Result<GuestInfo> {
        guest::ping(&self.vm).await
    }

    /// Pauses guest vCPUs.
    ///
    /// # Errors
    ///
    /// Fails unless running, or if the VMM rejects the request.
    pub async fn pause(&self) -> Result<()> {
        self.vm.pause().await.context("pause vm")
    }

    /// Resumes guest vCPUs.
    ///
    /// # Errors
    ///
    /// Fails unless paused, or if the VMM rejects the request.
    pub async fn resume(&self) -> Result<()> {
        self.vm.resume().await.context("resume vm")
    }

    /// Kills the VM without waiting; pair with [`Sandbox::wait`].
    pub fn kill(&self) {
        self.vm.kill();
    }

    /// Resolves when the VM has exited, for any reason.
    pub async fn wait(&self) -> VmExit {
        self.vm.wait().await
    }

    /// Removes the sandbox's files; the VM must have exited.
    ///
    /// # Errors
    ///
    /// Fails if the VM is still alive or a file cannot be removed.
    pub fn delete(mut self) -> Result<()> {
        // Same rule as containerd: a task must be stopped (Kill, then Wait) before Delete.
        let state = self.vm.state();
        if !matches!(state, VmState::Exited(_)) {
            bail!("cannot delete sandbox {} while its vm is {state}", self.id);
        }
        self.files.remove()
    }
}

/// On-disk state of a sandbox, removed on drop.
#[derive(Debug)]
struct Files {
    /// Writable rootfs clone at `sandboxes/<id>/rootfs.ext4`; `None` once removed.
    disk: Option<ClonedDisk>,
    /// `sandboxes/<id>`, the clone's parent directory; `None` once removed.
    sandbox_dir: Option<PathBuf>,
    /// `run/sandboxes/<id>`: VMM sockets and `console.log`.
    run_dir: PathBuf,
    /// Whether `run_dir` survives removal.
    logs: Logs,
}

impl Files {
    /// Idempotent: removes whatever is still present.
    fn remove(&mut self) -> Result<()> {
        if let Some(disk) = self.disk.take() {
            disk.remove().context("remove rootfs disk")?;
        }
        if let Some(dir) = self.sandbox_dir.take() {
            remove_dir(&dir)?;
        }
        if self.logs == Logs::Remove {
            remove_dir(&self.run_dir)?;
        }
        Ok(())
    }
}

impl Drop for Files {
    fn drop(&mut self) {
        // Destructors cannot report errors; `Sandbox::delete` is the error-reporting path.
        let _ = self.remove();
    }
}

/// Removes `dir` recursively; a directory that is already gone counts as success.
fn remove_dir(dir: &Path) -> Result<()> {
    match fs::remove_dir_all(dir) {
        Err(err) if err.kind() != io::ErrorKind::NotFound => {
            Err(err).with_context(|| format!("remove {}", dir.display()))
        }
        _ => Ok(()),
    }
}
