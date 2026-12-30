//! Firecracker process supervision: spawn, console log tailing, and the single reaper task.

use crate::error::{Error, Result};
use crate::spec::VmSpec;
use crate::state::VmExit;
use std::fs::{self, File};
use std::io::{self, Read, Seek, SeekFrom};
use std::os::unix::process::ExitStatusExt;
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::time::SystemTime;
use tokio::process::Command;
use tokio::sync::watch;

const API_SOCK: &str = "firecracker.sock";
const VSOCK_SOCK: &str = "vsock.sock";
const CONSOLE_LOG: &str = "console.log";
/// Maximum tail window read from `console.log` when building [`Error::Exited`].
const LOG_TAIL_BYTES: usize = 4096;
/// Number of `console.log` lines attached to [`Error::Exited`].
const LOG_TAIL_LINES: usize = 8;

/// A Firecracker process and the runtime files it owns.
///
/// The child lives in a single reaper task that kills the process when [`Process::kill`] is called
/// or this handle is dropped, removes the sockets, and then invokes the `on_exit` callback passed
/// to [`Process::spawn`]. `console.log` is kept for diagnostics.
#[derive(Debug)]
pub(super) struct Process {
    pid: Option<u32>,
    /// Firecracker REST API socket (`--api-sock`).
    api_sock: PathBuf,
    /// Host side of the hybrid `vsock` device.
    vsock_sock: PathBuf,
    /// Guest serial output plus VMM errors; outlives the process for diagnostics.
    console_log: PathBuf,
    /// One-shot kill signal shared with the reaper: sending `true` or dropping this sender
    /// triggers termination without requiring `&mut self`.
    kill: watch::Sender<bool>,
}

impl Process {
    /// Prepares `spec.run_dir`, starts Firecracker, and hands the child to a reaper task.
    ///
    /// `on_exit` is called once after the child exits and the sockets have been removed.
    pub(super) async fn spawn(
        bin: &Path,
        spec: &VmSpec,
        on_exit: impl FnOnce(VmExit) + Send + 'static,
    ) -> Result<Self> {
        let run_dir = spec.run_dir.clone();
        let api_sock = run_dir.join(API_SOCK);
        let vsock_sock = run_dir.join(VSOCK_SOCK);
        let console_log = run_dir.join(CONSOLE_LOG);

        // Batch directory setup, stale-socket cleanup, and log file creation into one blocking
        // hop so worker threads never stall on `std::fs` and `Command` gets raw `File` handles.
        let (stdout, stderr) = {
            let api_sock = api_sock.clone();
            let vsock_sock = vsock_sock.clone();
            let console_log = console_log.clone();
            tokio::task::spawn_blocking(move || -> Result<(File, File)> {
                fs::create_dir_all(&run_dir)
                    .map_err(Error::io(format!("create {}", run_dir.display())))?;
                // Firecracker refuses to bind a socket path left behind by an earlier VM.
                remove_if_exists(&api_sock)?;
                remove_if_exists(&vsock_sock)?;
                // Guest serial (stdout) and VMM errors (stderr) interleave into one file.
                let stdout = File::create(&console_log)
                    .map_err(Error::io(format!("create {}", console_log.display())))?;
                let stderr = stdout
                    .try_clone()
                    .map_err(Error::io(format!("clone {}", console_log.display())))?;
                Ok((stdout, stderr))
            })
            .await
            .map_err(|err| Error::Io {
                context: format!("prepare {}", spec.run_dir.display()),
                source: io::Error::other(err),
            })??
        };

        let mut child = Command::new(bin)
            .arg("--api-sock")
            .arg(&api_sock)
            // Suppress Firecracker's verbose info logs so `console.log` stays focused on guest
            // serial output and real VMM errors.
            .args(["--id", &spec.id, "--level", "Error"])
            .stdin(Stdio::null())
            .stdout(stdout)
            .stderr(stderr)
            // Last resort if the runtime shuts down before the reaper runs.
            .kill_on_drop(true)
            .spawn()
            .map_err(Error::io(format!("spawn {}", bin.display())))?;

        // Capture the PID before moving `child` into the detached reaper task.
        let pid = child.id();
        let (kill, mut kill_rx) = watch::channel(false);

        let reap_api = api_sock.clone();
        let reap_vsock = vsock_sock.clone();
        // Detached intentionally: `Drop` cannot `.await`, and callers synchronize on shutdown by
        // awaiting the `on_exit` signal (which fires only after socket cleanup completes).
        tokio::spawn(async move {
            // `biased;` prefers a natural exit over a simultaneous kill. Killing happens *after*
            // `select!` so the `!Send` `watch::Ref` returned by `wait_for` is dropped before
            // awaiting `child.wait()`.
            let exited = tokio::select! {
                biased;
                status = child.wait() => Some(status),
                // Fires on `Process::kill()` (`true`) or when `Process` is dropped (`Err`).
                _ = kill_rx.wait_for(|&killed| killed) => None,
            };
            let status = if let Some(status) = exited {
                status.ok()
            } else {
                let _ = child.start_kill();
                child.wait().await.ok()
            };
            // Order matters: sockets are gone before `on_exit` wakes any waiter.
            let _ = tokio::task::spawn_blocking(move || {
                let _ = fs::remove_file(reap_api);
                let _ = fs::remove_file(reap_vsock);
            })
            .await;
            on_exit(VmExit {
                code: status.and_then(|s| s.code()),
                signal: status.and_then(|s| s.signal()),
                at: SystemTime::now(),
            });
        });

        Ok(Self {
            pid,
            api_sock,
            vsock_sock,
            console_log,
            kill,
        })
    }

    pub(super) fn pid(&self) -> Option<u32> {
        self.pid
    }

    pub(super) fn api_sock(&self) -> &Path {
        &self.api_sock
    }

    pub(super) fn vsock_sock(&self) -> &Path {
        &self.vsock_sock
    }

    pub(super) fn console_log(&self) -> &Path {
        &self.console_log
    }

    /// Asks the reaper to kill the process; idempotent and returns immediately.
    pub(super) fn kill(&self) {
        self.kill.send_replace(true);
    }
}

/// Removes a stale socket path if present, propagating non-`NotFound` errors.
fn remove_if_exists(path: &Path) -> Result<()> {
    match fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(()),
        Err(err) => Err(Error::io(format!("remove {}", path.display()))(err)),
    }
}

/// Reads the last [`LOG_TAIL_LINES`] lines from the trailing [`LOG_TAIL_BYTES`] of `path`.
pub(super) async fn read_log_tail(path: PathBuf) -> String {
    tokio::task::spawn_blocking(move || read_log_tail_sync(&path))
        .await
        .unwrap_or_default()
}

/// Reads at most [`LOG_TAIL_BYTES`] from the end of `path` so a chatty guest cannot OOM the
/// host, and decodes lossily so invalid UTF-8 in serial output never erases crash diagnostics.
fn read_log_tail_sync(path: &Path) -> String {
    let Ok(mut file) = File::open(path) else {
        return String::new();
    };
    let window = u64::try_from(LOG_TAIL_BYTES).unwrap_or(u64::MAX);
    let len = file.metadata().map_or(0, |m| m.len());
    let offset = len.saturating_sub(window);
    if offset > 0 && file.seek(SeekFrom::Start(offset)).is_err() {
        return String::new();
    }
    let mut buf = Vec::with_capacity(LOG_TAIL_BYTES);
    let _ = file.take(window).read_to_end(&mut buf);

    let lossy = String::from_utf8_lossy(&buf);
    // Drop the leading partial line when we seeked into the middle of the file.
    let text = if offset > 0 {
        lossy
            .split_once('\n')
            .map_or(lossy.as_ref(), |(_, rest)| rest)
    } else {
        lossy.as_ref()
    };
    let mut lines: Vec<&str> = text.lines().rev().take(LOG_TAIL_LINES).collect();
    lines.reverse();
    lines.join(" | ")
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fmt::Write;
    use std::sync::atomic::{AtomicUsize, Ordering};

    fn temp_dir(tag: &str) -> PathBuf {
        static SEQ: AtomicUsize = AtomicUsize::new(0);
        let dir = std::env::temp_dir().join(format!(
            "yl-vmm-process-{tag}-{}-{}",
            std::process::id(),
            SEQ.fetch_add(1, Ordering::Relaxed)
        ));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).expect("create test dir");
        dir
    }

    #[test]
    fn log_tail_handles_non_utf8_and_bounded_truncation() {
        let dir = temp_dir("log-tail");

        assert_eq!(read_log_tail_sync(&dir.join("missing.log")), "");

        let binary_log = dir.join("binary.log");
        fs::write(&binary_log, b"boot\xffline\nsecond line\n").expect("write binary log");
        let tail = read_log_tail_sync(&binary_log);
        assert!(tail.contains("second line"), "got {tail:?}");
        assert!(tail.contains("boot"), "got {tail:?}");

        // Exceed LOG_TAIL_BYTES so the reader must seek from the end and skip the partial line.
        let big_log = dir.join("big.log");
        let mut content = String::new();
        for i in 0..300 {
            writeln!(content, "line-{i:03}-padding-padding-padding").expect("write string");
        }
        assert!(content.len() > LOG_TAIL_BYTES * 2);
        fs::write(&big_log, &content).expect("write big log");
        let tail = read_log_tail_sync(&big_log);
        let parts: Vec<&str> = tail.split(" | ").collect();
        assert_eq!(parts.len(), LOG_TAIL_LINES, "got {tail:?}");
        assert_eq!(parts[0], "line-292-padding-padding-padding");
        assert_eq!(
            parts[LOG_TAIL_LINES - 1],
            "line-299-padding-padding-padding"
        );

        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn remove_if_exists_ignores_missing_and_propagates_real_errors() {
        let dir = temp_dir("remove");
        remove_if_exists(&dir.join("absent.sock")).expect("missing path is ok");

        let file = dir.join("stale.sock");
        fs::write(&file, b"").expect("create file");
        remove_if_exists(&file).expect("remove existing file");
        assert!(!file.exists());

        let subdir = dir.join("not-a-socket");
        fs::create_dir(&subdir).expect("create subdir");
        let err = remove_if_exists(&subdir).expect_err("directory must fail");
        assert!(matches!(err, Error::Io { .. }), "got {err:?}");

        let _ = fs::remove_dir_all(&dir);
    }
}
