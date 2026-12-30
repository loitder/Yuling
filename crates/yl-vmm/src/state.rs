//! VM lifecycle states and the state machine shared by every hypervisor backend.

use crate::error::{Error, Result};
use std::fmt;
use std::future::Future;
use std::time::SystemTime;
use tokio::sync::{Mutex, watch};

/// Lifecycle state of a VM; maps one-to-one onto containerd task statuses.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum VmState {
    /// The VMM is up and configured, but guest vCPUs have not run yet.
    Created,
    /// Guest vCPUs are running.
    Running,
    /// Guest vCPUs are paused.
    Paused,
    /// The VMM process has exited; terminal.
    Exited(VmExit),
}

impl fmt::Display for VmState {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Created => f.write_str("created"),
            Self::Running => f.write_str("running"),
            Self::Paused => f.write_str("paused"),
            Self::Exited(exit) => write!(f, "exited ({exit})"),
        }
    }
}

/// How a VMM process ended.
///
/// A guest that reboots itself (`reboot=k`) makes the VMM exit with `code = Some(0)`; a
/// [`Vm::kill`](crate::Vm::kill) shows up as `signal = Some(9)`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct VmExit {
    /// Exit code, when the process exited normally.
    pub code: Option<i32>,
    /// Terminating signal, when the process was killed by one.
    pub signal: Option<i32>,
    /// When the exit was observed.
    pub at: SystemTime,
}

impl fmt::Display for VmExit {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match (self.code, self.signal) {
            (Some(code), _) => write!(f, "code={code}"),
            (None, Some(signal)) => write!(f, "signal={signal}"),
            (None, None) => f.write_str("status unknown"),
        }
    }
}

/// Single source of truth for a VM's [`VmState`].
///
/// Transitions run under one lock so "check state, call VMM, record new state" is atomic with
/// respect to other operations. Only the backend's process reaper may record [`VmState::Exited`],
/// and it wins over any transition still in flight.
#[derive(Debug)]
pub(crate) struct Lifecycle {
    /// Current state. A `watch` channel gives cheap reads for `state()` and lets any number of
    /// `wait()` callers sleep until the state becomes `Exited`.
    state: watch::Sender<VmState>,
    /// Serializes transitions. An async mutex, because it is held across the VMM API call.
    op: Mutex<()>,
}

impl Lifecycle {
    pub(crate) fn new() -> Self {
        Self {
            state: watch::Sender::new(VmState::Created),
            op: Mutex::new(()),
        }
    }

    pub(crate) fn state(&self) -> VmState {
        *self.state.borrow()
    }

    /// Fails with [`Error::InvalidState`] unless the VM is currently in `expected`.
    pub(crate) fn require(&self, op: &'static str, expected: VmState) -> Result<()> {
        match self.state() {
            state if state == expected => Ok(()),
            state => Err(Error::InvalidState { op, state }),
        }
    }

    /// Runs `call` if the VM is in `from`, then moves it to `to` unless it exited meanwhile.
    pub(crate) async fn transition(
        &self,
        op: &'static str,
        from: VmState,
        to: VmState,
        call: impl Future<Output = Result<()>>,
    ) -> Result<()> {
        let _guard = self.op.lock().await;
        self.require(op, from)?;
        // On failure the state is left untouched: the VMM rejected the change.
        call.await?;
        // The reaper does not take `op`, so the process may have died during `call`. Its
        // `Exited` is terminal and must not be overwritten by our `to`.
        self.state.send_if_modified(|state| {
            if matches!(state, VmState::Exited(_)) {
                return false;
            }
            *state = to;
            true
        });
        Ok(())
    }

    /// Records that the VMM process ended. Called once, by the process reaper.
    pub(crate) fn exited(&self, exit: VmExit) {
        // Deliberately skips `op`: an exit must be visible even while a transition is blocked
        // on a VMM that just died.
        self.state.send_replace(VmState::Exited(exit));
    }

    /// Resolves once the VM has exited; returns immediately if it already has.
    pub(crate) async fn wait(&self) -> VmExit {
        // `wait_for` checks the current value first, so a VM that already exited returns at once.
        let mut rx = self.state.subscribe();
        let state = rx
            .wait_for(|state| matches!(state, VmState::Exited(_)))
            .await
            .expect("lifecycle holds the sender while borrowed");
        match *state {
            VmState::Exited(exit) => exit,
            other => unreachable!("wait_for returned non-exited state {other}"),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::Arc;
    use std::sync::atomic::{AtomicUsize, Ordering};

    fn killed() -> VmExit {
        VmExit {
            code: None,
            signal: Some(9),
            at: SystemTime::UNIX_EPOCH,
        }
    }

    #[tokio::test]
    async fn transitions_follow_the_state_machine_and_never_reach_the_vmm_when_invalid() {
        let lc = Lifecycle::new();
        let calls = AtomicUsize::new(0);
        let call = || async {
            calls.fetch_add(1, Ordering::Relaxed);
            Ok(())
        };
        use VmState::{Created, Paused, Running};

        // (op, from, to, expected state afterwards, expect success)
        let steps = [
            ("pause", Running, Paused, Created, false),
            ("start", Created, Running, Running, true),
            ("start", Created, Running, Running, false),
            ("pause", Running, Paused, Paused, true),
            ("resume", Paused, Running, Running, true),
        ];
        let mut expected_calls = 0;
        for (op, from, to, after, ok) in steps {
            let res = lc.transition(op, from, to, call()).await;
            assert_eq!(res.is_ok(), ok, "{op} from {}: {res:?}", lc.state());
            if !ok {
                assert!(matches!(res, Err(Error::InvalidState { .. })), "{res:?}");
            }
            expected_calls += usize::from(ok);
            assert_eq!(lc.state(), after, "after {op}");
            assert_eq!(calls.load(Ordering::Relaxed), expected_calls, "after {op}");
        }

        let failed = lc
            .transition("pause", Running, Paused, async {
                Err(Error::Api {
                    method: "PATCH",
                    path: "/vm".to_owned(),
                    status: 400,
                    fault: "nope".to_owned(),
                })
            })
            .await;
        assert!(matches!(failed, Err(Error::Api { .. })), "{failed:?}");
        assert_eq!(lc.state(), Running, "failed VMM call must not change state");
    }

    #[tokio::test]
    async fn exit_wins_over_in_flight_transition_and_wakes_every_waiter() {
        let lc = Arc::new(Lifecycle::new());
        let waiters: Vec<_> = (0..3)
            .map(|_| {
                tokio::spawn({
                    let lc = Arc::clone(&lc);
                    async move { lc.wait().await }
                })
            })
            .collect();

        // The process dies while `start` is talking to the VMM.
        let start = lc.transition("start", VmState::Created, VmState::Running, async {
            lc.exited(killed());
            Ok(())
        });
        start.await.expect("start call itself succeeded");
        assert_eq!(lc.state(), VmState::Exited(killed()));

        for waiter in waiters {
            assert_eq!(waiter.await.expect("waiter task"), killed());
        }
        assert_eq!(lc.wait().await, killed(), "late waiter returns immediately");

        let err = lc
            .transition("pause", VmState::Running, VmState::Paused, async { Ok(()) })
            .await
            .expect_err("exited is terminal");
        assert!(matches!(
            err,
            Error::InvalidState {
                op: "pause",
                state: VmState::Exited(_)
            }
        ));
    }
}
