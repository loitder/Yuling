//! Generated Protobuf and `ttrpc` bindings for Yuling intra-node `ShimExtService`.
//!
//! All wire types and `ttrpc` service traits/clients are compiled directly from
//! `api/proto/yuling/shim/v1/shim_ext.proto` in pure Rust without requiring `protoc`.

/// Generated `yuling.shim.v1` Protobuf messages and async `ShimExtService` `ttrpc` bindings.
#[allow(
    clippy::all,
    clippy::pedantic,
    dead_code,
    missing_docs,
    non_camel_case_types,
    non_snake_case,
    non_upper_case_globals,
    trivial_casts,
    unreachable_pub,
    unused_imports,
    unused_mut,
    unused_qualifications,
    unused_results
)]
pub mod v1 {
    pub mod shim_ext {
        include!(concat!(env!("OUT_DIR"), "/shim_ext.rs"));
    }

    pub mod shim_ext_ttrpc {
        include!(concat!(env!("OUT_DIR"), "/shim_ext_ttrpc.rs"));
    }
}
