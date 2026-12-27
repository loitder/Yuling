# Yuling Agent Guidelines

Keep this file minimal as a routing index. Detailed rules live in skills and `docs/` as the single source of truth.

## Mandatory Routing (Read Before Editing)

- **Go (`cmd/`, `internal/`, `pkg/`, `configs/`, `go.mod`)**: MUST read [.agents/skills/onex-k8s-design/SKILL.md](.agents/skills/onex-k8s-design/SKILL.md) first (and its `references/` for config/options or new daemons/CLIs).
- **Rust (`crates/`, `Cargo.toml`)**: MUST follow `rust-best-practices`.
- **Protobuf (`api/proto/`)**: Read [docs/api-design.md](docs/api-design.md); never hand-edit `api/gen/go/`, regenerate via `make proto`.
- **Architecture & Milestones (`M1–M5`)**: Read [docs/architecture.md](docs/architecture.md).
- **Git Commits & AI Attribution**: MUST read [.agents/skills/git-conventions/SKILL.md](.agents/skills/git-conventions/SKILL.md) before committing (Conventional Commits ≤ 72 chars; human Author only; use `Assisted-by: <Tool> (<Model>)` and never AI `Co-authored-by:`).

## Core Invariants

- **Go/Rust boundary**: `yl-master` / `ylet` / `ylctl` in Go; `yl-shim` (`containerd-shim-yuling-v2`, lightweight `ttrpc` over UDS — no `tonic`/`hyper`/`h2`) and `yl-agent` in Rust; no Lua/OpenResty.
- **Dynamic nodes**: `ylet` registers and heartbeats to `yl-master` via `ClusterService`; never hardcode static node endpoints in `yl-master`.
- **Thin `cmd/`**: `cmd/<svc>/` only wires CLI/options; runtime `Config`/`Server` lives in `internal/<svc>/`; only `pkg/app/config.go` imports `viper`.
- **High-signal tests only**: test state machines, concurrency, protocol/security boundaries, and real bug regressions; never write boilerplate tests for flag parsers, help text, constants, or Fake pass-through wrappers.

## Verification

Run `make check` before hand-off. Also run `make build-all` and `make lima-smoke` when changing binaries, cross-compilation, Lima setup, or cross-language RPCs.
