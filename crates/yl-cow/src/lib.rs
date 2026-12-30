//! Copy-on-write disk cloning and snapshot storage primitives for Yuling MicroVMs.

mod error;
mod reflink;

pub use error::CowError;
pub use reflink::{ClonedDisk, CowStore};

const _: () = {
    const fn assert_send_sync<T: Send + Sync>() {}
    assert_send_sync::<CowStore>();
    assert_send_sync::<ClonedDisk>();
    assert_send_sync::<CowError>();
};
