//! Shared wire protocol and domain identifiers between `yl-shim` and `yld`.

use serde::{Deserialize, Serialize, de::DeserializeOwned};
use std::fmt;
use std::io::{self, Read, Write};
use std::str::FromStr;

/// Default `virtio-vsock` port listened on by `yld` inside the guest.
pub const DEFAULT_VSOCK_PORT: u32 = 9000;

/// Maximum encoded size of a single control request frame (256 KiB).
pub const MAX_CONTROL_FRAME_BYTES: usize = 256 * 1024;

/// Maximum encoded size of a single event or output chunk frame (1 MiB).
pub const MAX_EVENT_FRAME_BYTES: usize = 1024 * 1024;

/// Canonical 32-character lowercase hexadecimal sandbox identifier.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
#[serde(try_from = "String", into = "String")]
pub struct SandboxId(String);

impl SandboxId {
    /// Expected ASCII length of a valid sandbox identifier.
    pub const LEN: usize = 32;

    /// Validates and constructs a [`SandboxId`] from a 32-character lowercase hex string.
    ///
    /// # Errors
    ///
    /// Returns [`InvalidSandboxIdError`] if `raw` is not exactly 32 lowercase ASCII hex characters.
    pub fn try_new(raw: impl Into<String>) -> Result<Self, InvalidSandboxIdError> {
        let candidate = raw.into();
        if candidate.len() != Self::LEN
            || !candidate
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        {
            return Err(InvalidSandboxIdError { invalid: candidate });
        }
        Ok(Self(candidate))
    }

    /// Borrows the identifier as a string slice.
    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }
}

impl AsRef<str> for SandboxId {
    fn as_ref(&self) -> &str {
        self.as_str()
    }
}

impl fmt::Display for SandboxId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

impl FromStr for SandboxId {
    type Err = InvalidSandboxIdError;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        Self::try_new(s)
    }
}

impl TryFrom<String> for SandboxId {
    type Error = InvalidSandboxIdError;

    fn try_from(value: String) -> Result<Self, Self::Error> {
        Self::try_new(value)
    }
}

impl From<SandboxId> for String {
    fn from(id: SandboxId) -> Self {
        id.0
    }
}

/// Validation failure returned when parsing an invalid [`SandboxId`].
#[must_use]
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct InvalidSandboxIdError {
    invalid: String,
}

impl InvalidSandboxIdError {
    /// Returns the rejected input string.
    #[must_use]
    pub fn invalid_input(&self) -> &str {
        &self.invalid
    }
}

impl fmt::Display for InvalidSandboxIdError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(
            f,
            "invalid sandbox id {:?}: expected 32 lowercase hex characters",
            self.invalid
        )
    }
}

impl std::error::Error for InvalidSandboxIdError {}

/// Requests sent from host `yl-shim` to guest `yld` over `virtio-vsock`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
#[non_exhaustive]
pub enum GuestRequest {
    /// Health probe verifying that PID 1 guest daemon is responsive.
    Ping,
    /// Starts a streaming command session inside its own process group and cgroup leaf.
    ExecStart {
        /// Caller-assigned unique execution identifier within this sandbox.
        exec_id: String,
        /// Direct `execve` argument vector (`argv[0]` is program).
        argv: Vec<String>,
        /// Absolute working directory inside the guest filesystem.
        cwd: String,
        /// Explicit environment variable pairs passed to the spawned process.
        env: Vec<(String, String)>,
    },
    /// Delivers a POSIX signal to an active command's process group without stopping the VM.
    ExecSignal {
        /// Target execution session identifier.
        exec_id: String,
        /// POSIX signal number (such as `SIGTERM` or `SIGKILL`).
        signal: i32,
    },
    /// Flushes buffers and drops external sockets immediately prior to taking a VM snapshot.
    Quiesce,
    /// Runs immediately after snapshot restore or fork to resync clock and entropy.
    PostRestore {
        /// Fresh 128-bit hex generation identifier for tracing and PRNG reseed mixes.
        generation_id: String,
    },
}

/// Standard output stream selector for [`GuestEvent::OutputChunk`].
#[derive(Copy, Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum OutputStream {
    /// Standard output (`fd 1`).
    Stdout,
    /// Standard error (`fd 2`).
    Stderr,
}

/// Machine-readable error categories returned by `yld`.
#[derive(Copy, Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
#[non_exhaustive]
pub enum GuestErrorCode {
    /// Malformed or unsupported request arguments.
    InvalidInput,
    /// Requested file, working directory, or execution ID does not exist.
    NotFound,
    /// Operation failed inside the guest operating system.
    Internal,
    /// Capability is scheduled for a subsequent milestone.
    Unimplemented,
}

/// Responses and streaming events emitted by `yld` over `virtio-vsock`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
#[non_exhaustive]
pub enum GuestEvent {
    /// Reply to [`GuestRequest::Ping`].
    Pong {
        /// Semantic version of `yld`.
        version: String,
        /// Guest PID of `yld` (expected to be `1`).
        pid: u32,
    },
    /// Incremental byte chunk produced by an active command stream.
    OutputChunk {
        /// Originating output descriptor.
        stream: OutputStream,
        /// Raw bytes emitted by the process.
        data: Vec<u8>,
    },
    /// Terminal event indicating command completion.
    ExecExit {
        /// Process exit status (or `128 + signal` if terminated by signal).
        exit_code: i32,
        /// Whether `stdout` exceeded the per-stream retention cap.
        stdout_truncated: bool,
        /// Whether `stderr` exceeded the per-stream retention cap.
        stderr_truncated: bool,
    },
    /// Generic acknowledgement for lifecycle hooks (`Quiesce`, `PostRestore`, `ExecSignal`).
    Ack,
    /// Structured execution or protocol error that leaves the sandbox alive.
    Error {
        /// Machine-readable error category.
        code: GuestErrorCode,
        /// Human-readable diagnostic message.
        message: String,
    },
}

/// Wire framing errors encountered while encoding or decoding length-prefixed messages.
#[must_use]
#[derive(Debug)]
#[non_exhaustive]
pub enum FrameError {
    /// Connection closed cleanly before any header byte of the next frame arrived.
    UnexpectedEof,
    /// Underlying stream I/O error.
    Io(io::Error),
    /// Frame payload size is zero or exceeds the configured byte bound.
    FrameTooLarge {
        /// Declared or encoded payload size in bytes.
        size: usize,
        /// Maximum permitted payload size in bytes.
        limit: usize,
    },
    /// JSON serialization or deserialization failed.
    Codec(serde_json::Error),
}

impl fmt::Display for FrameError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::UnexpectedEof => f.write_str("connection closed before frame header completed"),
            Self::Io(err) => write!(f, "frame transport i/o failed: {err}"),
            Self::FrameTooLarge { size, limit } => {
                write!(
                    f,
                    "frame payload of {size} bytes exceeds limit of {limit} bytes"
                )
            }
            Self::Codec(err) => write!(f, "frame json codec failed: {err}"),
        }
    }
}

impl std::error::Error for FrameError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::UnexpectedEof | Self::FrameTooLarge { .. } => None,
            Self::Io(err) => Some(err),
            Self::Codec(err) => Some(err),
        }
    }
}

impl From<io::Error> for FrameError {
    fn from(err: io::Error) -> Self {
        if err.kind() == io::ErrorKind::UnexpectedEof {
            Self::UnexpectedEof
        } else {
            Self::Io(err)
        }
    }
}

impl From<serde_json::Error> for FrameError {
    fn from(err: serde_json::Error) -> Self {
        Self::Codec(err)
    }
}

/// Encodes `message` as a 4-byte big-endian length prefix followed by UTF-8 JSON bytes.
///
/// # Errors
///
/// Returns [`FrameError::FrameTooLarge`] before writing any bytes if the serialized payload
/// exceeds `limit` or `u32::MAX`, or [`FrameError::Io`] if writing to `writer` fails.
pub fn write_frame<W: Write, T: Serialize>(
    writer: &mut W,
    message: &T,
    limit: usize,
) -> Result<(), FrameError> {
    let payload = serde_json::to_vec(message)?;
    let size = payload.len();
    if size == 0 || size > limit {
        return Err(FrameError::FrameTooLarge { size, limit });
    }
    let len_u32 = u32::try_from(size).map_err(|_| FrameError::FrameTooLarge { size, limit })?;
    writer.write_all(&len_u32.to_be_bytes())?;
    writer.write_all(&payload)?;
    writer.flush()?;
    Ok(())
}

/// Reads and decodes a single length-prefixed JSON frame, enforcing `limit` before allocation.
///
/// # Errors
///
/// Returns [`FrameError::UnexpectedEof`] if the peer closes before delivering a full frame,
/// [`FrameError::FrameTooLarge`] if the declared length is `0` or exceeds `limit`, or
/// [`FrameError::Codec`] if the JSON payload does not match `T`.
pub fn read_frame<R: Read, T: DeserializeOwned>(
    reader: &mut R,
    limit: usize,
) -> Result<T, FrameError> {
    let mut header = [0_u8; 4];
    reader.read_exact(&mut header)?;
    let size = u32::from_be_bytes(header) as usize;
    if size == 0 || size > limit {
        return Err(FrameError::FrameTooLarge { size, limit });
    }
    let mut payload = vec![0_u8; size];
    reader.read_exact(&mut payload)?;
    let decoded = serde_json::from_slice(&payload)?;
    Ok(decoded)
}

/// Asynchronously encodes `message` as a 4-byte big-endian length prefix followed by UTF-8 JSON.
///
/// Enabled by the additive `tokio` feature so guest `yld` remains free of async runtime bloat.
///
/// # Errors
///
/// Returns [`FrameError::FrameTooLarge`] before writing any bytes if the serialized payload
/// exceeds `limit` or `u32::MAX`, or [`FrameError::Io`] if writing to `writer` fails.
#[cfg(feature = "tokio")]
pub async fn write_frame_async<W, T>(
    writer: &mut W,
    message: &T,
    limit: usize,
) -> Result<(), FrameError>
where
    W: tokio::io::AsyncWrite + Unpin,
    T: Serialize + Sync,
{
    use tokio::io::AsyncWriteExt as _;

    let payload = serde_json::to_vec(message)?;
    let size = payload.len();
    if size == 0 || size > limit {
        return Err(FrameError::FrameTooLarge { size, limit });
    }
    let len_u32 = u32::try_from(size).map_err(|_| FrameError::FrameTooLarge { size, limit })?;
    writer.write_all(&len_u32.to_be_bytes()).await?;
    writer.write_all(&payload).await?;
    writer.flush().await?;
    Ok(())
}

/// Asynchronously reads and decodes a single length-prefixed JSON frame, enforcing `limit`
/// before allocating the payload buffer.
///
/// # Errors
///
/// Returns [`FrameError::UnexpectedEof`] if the peer closes before delivering a full frame,
/// [`FrameError::FrameTooLarge`] if the declared length is `0` or exceeds `limit`, or
/// [`FrameError::Codec`] if the JSON payload does not match `T`.
#[cfg(feature = "tokio")]
pub async fn read_frame_async<R, T>(reader: &mut R, limit: usize) -> Result<T, FrameError>
where
    R: tokio::io::AsyncRead + Unpin,
    T: DeserializeOwned,
{
    use tokio::io::AsyncReadExt as _;

    let mut header = [0_u8; 4];
    reader.read_exact(&mut header).await?;
    let size = u32::from_be_bytes(header) as usize;
    if size == 0 || size > limit {
        return Err(FrameError::FrameTooLarge { size, limit });
    }
    let mut payload = vec![0_u8; size];
    reader.read_exact(&mut payload).await?;
    let decoded = serde_json::from_slice(&payload)?;
    Ok(decoded)
}

const _: () = {
    const fn assert_send_sync<T: Send + Sync>() {}
    assert_send_sync::<SandboxId>();
    assert_send_sync::<InvalidSandboxIdError>();
    assert_send_sync::<GuestRequest>();
    assert_send_sync::<GuestEvent>();
    assert_send_sync::<FrameError>();
};
