# Yuling API Contracts

This directory holds language-agnostic API schemas as the single source of truth:

- `proto/yuling/node/v1/`: Southbound Node API v1 gRPC contract shared by the Go control plane (`yl-master`, `ylctl`) and the Rust compute node runtime (`ylet`).
- `gen/go/`: Auto-generated Go Protobuf/gRPC stubs produced by `make proto` (`buf generate`). Never edit files under `gen/` by hand.

Rust bindings are compiled directly from `proto/` in pure Rust (`protox` + `tonic-prost-build`) by `crates/yl-node-api` during `cargo build`, so neither Go nor Rust builds require a system `protoc` binary.
