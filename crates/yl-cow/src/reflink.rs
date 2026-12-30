//! Atomic `ioctl(FICLONE)` copy-on-write disk cloning anchored to a single CoW storage root.

use crate::error::CowError;
use std::fs;
use std::path::{Component, Path, PathBuf};
use yl_proto::SandboxId;

/// Anchored copy-on-write storage root expected to reside on an XFS (`reflink=1`) volume.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CowStore {
    root: PathBuf,
}

impl CowStore {
    /// Creates a [`CowStore`] rooted at `root` without performing filesystem I/O.
    #[must_use]
    pub fn new(root: impl Into<PathBuf>) -> Self {
        Self { root: root.into() }
    }

    /// Returns the configured CoW root directory.
    #[must_use]
    pub fn root(&self) -> &Path {
        &self.root
    }

    /// Derives a writable sandbox rootfs at `dst` from a read-only `template` using an atomic
    /// `ioctl(FICLONE)` reflink clone.
    ///
    /// Never silently falls back to a full byte copy when reflink is unsupported.
    ///
    /// # Errors
    ///
    /// Returns [`CowError::InvalidPath`] if `dst` escapes [`Self::root`] or lacks a valid parent,
    /// [`CowError::AlreadyExists`] if `dst` already exists, [`CowError::ReflinkUnsupported`] if
    /// the kernel rejects `FICLONE`, [`CowError::UnsupportedPlatform`] on non-Linux hosts, or
    /// [`CowError::Io`] on other filesystem failures.
    pub fn clone_disk(
        &self,
        template: impl AsRef<Path>,
        dst: impl AsRef<Path>,
    ) -> Result<ClonedDisk, CowError> {
        let src = template.as_ref();
        let dst = dst.as_ref();

        validate_destination(&self.root, dst)?;
        if dst.exists() {
            return Err(CowError::AlreadyExists {
                path: dst.to_path_buf(),
            });
        }

        #[cfg(target_os = "linux")]
        {
            linux::atomic_ficlone(src, dst)?;
            Ok(ClonedDisk {
                path: dst.to_path_buf(),
            })
        }

        #[cfg(not(target_os = "linux"))]
        {
            let _ = src;
            Err(CowError::UnsupportedPlatform)
        }
    }

    /// Prepares a writable active rootfs image at `<root>/sandboxes/<sandbox_id>/rootfs.ext4`
    /// cloned from the read-only committed `template` image.
    ///
    /// # Errors
    ///
    /// Propagates any error from [`Self::clone_disk`].
    pub fn prepare_sandbox_rootfs(
        &self,
        template: impl AsRef<Path>,
        sandbox_id: &SandboxId,
    ) -> Result<ClonedDisk, CowError> {
        let dst = self
            .root
            .join("sandboxes")
            .join(sandbox_id.as_str())
            .join("rootfs.ext4");
        self.clone_disk(template, dst)
    }
}

/// Owned handle to a writable disk image cloned on the CoW volume.
#[derive(Debug)]
pub struct ClonedDisk {
    path: PathBuf,
}

impl ClonedDisk {
    /// Returns the filesystem path to the writable cloned disk image.
    #[must_use]
    pub fn path(&self) -> &Path {
        &self.path
    }

    /// Explicitly removes the cloned disk image, surfacing any filesystem error to the caller.
    ///
    /// # Errors
    ///
    /// Returns [`CowError::Io`] if unlinking the file fails (ignoring `NotFound` for idempotency).
    pub fn remove(self) -> Result<(), CowError> {
        match fs::remove_file(&self.path) {
            Ok(()) => Ok(()),
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => Ok(()),
            Err(source) => Err(CowError::Io {
                op: "remove cloned disk",
                path: self.path,
                source,
            }),
        }
    }
}

fn validate_destination(root: &Path, dst: &Path) -> Result<(), CowError> {
    if !dst.is_absolute() || !root.is_absolute() {
        return Err(CowError::InvalidPath {
            path: dst.to_path_buf(),
            reason: "store root and destination must be absolute paths",
        });
    }
    if dst
        .components()
        .any(|c| matches!(c, Component::ParentDir | Component::CurDir))
    {
        return Err(CowError::InvalidPath {
            path: dst.to_path_buf(),
            reason: "destination path must not contain '.' or '..' traversal segments",
        });
    }
    if !dst.starts_with(root) || dst == root {
        return Err(CowError::InvalidPath {
            path: dst.to_path_buf(),
            reason: "destination path escapes configured CoW store root",
        });
    }
    if dst.file_name().is_none() || dst.parent().is_none() {
        return Err(CowError::InvalidPath {
            path: dst.to_path_buf(),
            reason: "destination path must include a file name and parent directory",
        });
    }
    Ok(())
}

#[cfg(target_os = "linux")]
mod linux {
    use crate::error::CowError;
    use std::fs::{self, OpenOptions};
    use std::io;
    use std::os::fd::AsRawFd;
    use std::os::unix::fs::OpenOptionsExt;
    use std::path::{Path, PathBuf};
    use std::sync::atomic::{AtomicU64, Ordering};

    // Linux VFS extent clone ioctl (<linux/fs.h>: _IOW(0x94, 9, int)).
    const FICLONE_IOCTL: u32 = 0x4004_9409;

    #[cfg(target_env = "musl")]
    type IoctlCmd = libc::c_int;
    #[cfg(not(target_env = "musl"))]
    type IoctlCmd = libc::c_ulong;

    const fn ioctl_cmd(code: u32) -> IoctlCmd {
        code as IoctlCmd
    }

    static TEMP_SEQ: AtomicU64 = AtomicU64::new(1);

    struct TempFileGuard {
        path: Option<PathBuf>,
    }

    impl TempFileGuard {
        fn new(path: PathBuf) -> Self {
            Self { path: Some(path) }
        }

        fn disarm(&mut self) {
            self.path = None;
        }
    }

    impl Drop for TempFileGuard {
        fn drop(&mut self) {
            if let Some(path) = self.path.take() {
                let _ = fs::remove_file(path);
            }
        }
    }

    pub fn atomic_ficlone(src: &Path, dst: &Path) -> Result<(), CowError> {
        let parent = dst.parent().ok_or_else(|| CowError::InvalidPath {
            path: dst.to_path_buf(),
            reason: "destination has no parent directory",
        })?;
        fs::create_dir_all(parent).map_err(|source| CowError::Io {
            op: "create destination directory",
            path: parent.to_path_buf(),
            source,
        })?;

        let src_file = OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_NOFOLLOW | libc::O_CLOEXEC)
            .open(src)
            .map_err(|source| CowError::Io {
                op: "open template image",
                path: src.to_path_buf(),
                source,
            })?;

        let seq = TEMP_SEQ.fetch_add(1, Ordering::Relaxed);
        let file_name = dst
            .file_name()
            .and_then(|n| n.to_str())
            .unwrap_or("disk.img");
        let tmp_path = parent.join(format!(".{file_name}.tmp-{}-{seq}", std::process::id()));
        let mut guard = TempFileGuard::new(tmp_path.clone());

        let dst_file = OpenOptions::new()
            .read(true)
            .write(true)
            .create_new(true)
            .mode(0o660)
            .custom_flags(libc::O_NOFOLLOW | libc::O_CLOEXEC)
            .open(&tmp_path)
            .map_err(|source| CowError::Io {
                op: "create temporary clone file",
                path: tmp_path.clone(),
                source,
            })?;

        // SAFETY: `FICLONE` takes destination fd and source fd by integer value to share extents.
        let rc = unsafe {
            libc::ioctl(
                dst_file.as_raw_fd(),
                ioctl_cmd(FICLONE_IOCTL),
                src_file.as_raw_fd(),
            )
        };
        if rc < 0 {
            let err = io::Error::last_os_error();
            if matches!(
                err.raw_os_error(),
                Some(libc::EOPNOTSUPP | libc::EINVAL | libc::EXDEV | libc::ENOTTY)
            ) {
                return Err(CowError::ReflinkUnsupported {
                    src: src.to_path_buf(),
                    dst: dst.to_path_buf(),
                    source: err,
                });
            }
            return Err(CowError::Io {
                op: "ioctl(FICLONE)",
                path: dst.to_path_buf(),
                source: err,
            });
        }

        // Release descriptor before publishing via hard_link + unlink so `AlreadyExists` never overwrites.
        drop(dst_file);

        fs::hard_link(&tmp_path, dst).map_err(|source| {
            if source.kind() == io::ErrorKind::AlreadyExists {
                CowError::AlreadyExists {
                    path: dst.to_path_buf(),
                }
            } else {
                CowError::Io {
                    op: "publish cloned disk",
                    path: dst.to_path_buf(),
                    source,
                }
            }
        })?;

        // Remove temporary directory entry; the published `dst` link remains intact.
        let _ = fs::remove_file(&tmp_path);
        guard.disarm();
        Ok(())
    }
}
