//! Structured error types for copy-on-write disk operations.

use std::fmt;
use std::io;
use std::path::PathBuf;

/// Failure returned by [`crate::CowStore`] or [`crate::ClonedDisk`] operations.
#[must_use]
#[derive(Debug)]
#[non_exhaustive]
pub enum CowError {
    /// Destination disk path already exists; refusing to overwrite a potentially live VM disk.
    AlreadyExists {
        /// Conflicting destination path.
        path: PathBuf,
    },
    /// Underlying filesystem rejected `ioctl(FICLONE)` (e.g., non-reflink FS or cross-device clone).
    ReflinkUnsupported {
        /// Source read-only template path.
        src: PathBuf,
        /// Target writable disk path.
        dst: PathBuf,
        /// Kernel error reported by `ioctl(FICLONE)`.
        source: io::Error,
    },
    /// Host operating system does not support Linux `ioctl(FICLONE)`.
    UnsupportedPlatform,
    /// Caller supplied a path that escapes the store root or lacks a valid filename/parent.
    InvalidPath {
        /// Rejected path.
        path: PathBuf,
        /// Short explanation of the path invariant violation.
        reason: &'static str,
    },
    /// Underlying filesystem I/O error.
    Io {
        /// Short operation label (such as `"open template"` or `"remove cloned disk"`).
        op: &'static str,
        /// Path associated with the I/O failure.
        path: PathBuf,
        /// Underlying OS error.
        source: io::Error,
    },
}

impl fmt::Display for CowError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::AlreadyExists { path } => {
                write!(f, "destination disk already exists: {}", path.display())
            }
            Self::ReflinkUnsupported { src, dst, source } => write!(
                f,
                "reflink clone unsupported from {} to {} ({source}); mount XFS with reflink=1 on the same volume",
                src.display(),
                dst.display()
            ),
            Self::UnsupportedPlatform => {
                f.write_str("XFS ioctl(FICLONE) copy-on-write cloning requires Linux")
            }
            Self::InvalidPath { path, reason } => {
                write!(f, "invalid cow path {}: {reason}", path.display())
            }
            Self::Io { op, path, source } => {
                write!(f, "cow {op} failed on {}: {source}", path.display())
            }
        }
    }
}

impl std::error::Error for CowError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::ReflinkUnsupported { source, .. } | Self::Io { source, .. } => Some(source),
            Self::AlreadyExists { .. } | Self::UnsupportedPlatform | Self::InvalidPath { .. } => {
                None
            }
        }
    }
}
