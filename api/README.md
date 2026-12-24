# Yuling API Contracts

This directory holds language-agnostic API schemas as the single source of truth:

- `proto/yuling/master/v1/`: Control-plane `ClusterService` standard gRPC contract for compute node registration, lease heartbeats, and graceful deregistration (`ylet` → `yl-master`).
- `proto/yuling/node/v1/`: Cluster-to-node Node API v1 standard gRPC contract between Go `yl-master`/`ylctl` and Go `ylet`.
- `proto/yuling/shim/v1/`: Intra-node `ShimExtService` `ttrpc` contract over Unix domain sockets — the Go (`ylet`) ↔ Rust (`yl-shim`) cross-language boundary.
- `gen/go/`: Auto-generated Go Protobuf, gRPC, and `ttrpc` stubs produced by `make proto` (`buf generate`). Never edit files under `gen/` by hand.

Rust `ttrpc` bindings are compiled directly from `proto/yuling/shim/v1/` in pure Rust (`ttrpc-codegen`) by `crates/yl-shim-api` during `cargo build`, so neither Go nor Rust builds require a system `protoc` binary.
