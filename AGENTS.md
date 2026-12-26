# Yuling Repository Agent Guidelines

This file is always loaded at the start of every session. All coding agents working in this repository **MUST** follow the rules and skill routing below before designing, editing, or refactoring code.

---

## 1. Mandatory Skill & Document Routing

Before writing or modifying code in a given area, read the corresponding guide first:

| Task Scope | Mandatory Reference |
| :--- | :--- |
| Any **Go** code (`cmd/`, `internal/`, `pkg/`, `go.mod`, `configs/*.yaml`) | Read [.agents/skills/onex-k8s-design/SKILL.md](.agents/skills/onex-k8s-design/SKILL.md) first |
| Adding/editing **CLI flags, YAML configs, env vars, or `pkg/options`** | Also read [.agents/skills/onex-k8s-design/references/config-architecture.md](.agents/skills/onex-k8s-design/references/config-architecture.md) |
| Adding a **new Go daemon or `ylctl` subcommand** | Also read [.agents/skills/onex-k8s-design/references/cli-and-app-layout.md](.agents/skills/onex-k8s-design/references/cli-and-app-layout.md) |
| Any **Rust** code (`crates/`, `Cargo.toml`) | Follow `rust-best-practices` (no `unwrap` outside tests/`main`, `// SAFETY:` on every `unsafe`, zero Clippy warnings across all 3 targets) |
| Any **Protobuf / RPC contract** (`api/proto/`) | Read [docs/api-design.md](docs/api-design.md); run `make proto` and `make proto-check` |
| Architecture decisions or milestone work (`M1–M5`) | Read [docs/architecture.md](docs/architecture.md) first |

---

## 2. Non-Negotiable Architecture Red Lines

1. **Go + Rust Dual-Stack Boundary (`containerd-shim-v2` + `ttrpc`)**:
   - **Go plane**: `yl-master` (`internal/apiserver` + `internal/master`), `ylet`, `ylctl`, and future `yl-proxy` / `yl-egress`. Never introduce Lua / OpenResty.
   - **Rust plane**: `crates/yl-shim` (`containerd-shim-yuling-v2`), `crates/yl-shim-api`, `crates/yl-proto`, `crates/yl-agent`, and future `yl-vmm` / `yl-cow` / `yl-net`.
   - **Per-sandbox `yl-shim` stays lightweight**: keep `yl-shim` on `ttrpc` over UDS; **never** add `tonic`, `hyper`, `h2`, or `protoc` system dependencies back into Rust crates.
2. **Dynamic Cluster Topology**:
   - `yl-master` must **never** hardcode a static compute node endpoint (`PrimaryNode`). Nodes join actively via `ClusterService` (`RegisterNode` / `Heartbeat` / `DeregisterNode`) into `NodeRegistry` and are dialed lazily through `ClientPool`.
3. **API Contract SSOT**:
   - `api/proto/` is the single source of truth for internal RPCs (`master/v1`, `node/v1`, `shim/v1`).
   - **Never** hand-edit files under `api/gen/go/`. Always regenerate via `make proto`.

---

## 3. Go `onex` / Kubernetes Design Rules (Always Enforce)

Even for small edits, strictly enforce these core rules from `onex-k8s-design`:

1. **Keep `cmd/<svc>/` razor-thin**:
   - `cmd/<svc>/` may only contain `main.go`, `app/server.go`, and `app/options/options.go`.
   - **Never** put `Config`, `CompletedConfig`, `RuntimeConfig`, `Server`, or goroutine orchestration under `cmd/`. Put `Config → Complete() CompletedConfig → New()` and `Server.Run(ctx)` inside `internal/<svc>/`.
   - `internal/*` must have **zero** `cobra`, `pflag`, or `viper` imports.
2. **Structured `Options` & 1:1 Dotted Naming**:
   - Shared infrastructure options (`HTTPOptions`, `GRPCOptions`, future `RedisOptions`, etc.) live in `pkg/options/` with `With<Name>Prefix(...)`. Never flatten all flags into one giant `ServerOptions` struct.
   - CLI flags, YAML/`mapstructure` keys, and env vars must align 1:1 in `kebab-case` with dotted section prefixes:
     - CLI: `--http.addr`, `--cluster-grpc.endpoint`, `--node.data-dir`
     - YAML: `http.addr`, `cluster-grpc.endpoint`, `node.data-dir`
     - Env: `YL_MASTER_HTTP_ADDR`, `YL_MASTER_CLUSTER_GRPC_ENDPOINT`, `YLET_NODE_DATA_DIR`
3. **Viper Isolation**:
   - **Only `pkg/app/config.go` may import `github.com/spf13/viper`**.
   - Never use the global `viper.*` singleton; always use an isolated `viper.New()` with `v.BindPFlag` (skipping `config`/`help`/`version`) and `v.UnmarshalExact` so misspelled YAML keys fail fast.
   - Every daemon must maintain an up-to-date `configs/<svc>.yaml` template and a test in `cmd/<svc>/app/server_test.go` that loads and validates it.
4. **Error Aggregation & Concurrency**:
   - Use Go stdlib `errors.Join(errs...)` in `Validate()` — never pull in `k8s.io/apimachinery`.
   - Every goroutine must have a clear cancellation/exit path (`ctx.Done()` + `sync.WaitGroup` or buffered error channel).

---

## 4. Required Verification Before Hand-Off

Run and fix all reported issues before finishing any code change:

```bash
make check        # buf lint + proto-check + gofmt/vet/test -race + cargo fmt/3-target clippy/test
```

When changing binary targets, cross-compilation, Lima provisioning, or cross-language RPC paths, also verify:

```bash
make build-all    # Linux ARM64 + AMD64 static release binaries
make lima-smoke   # End-to-end verification on yuling-dev (ARM64 nested KVM + XFS + containerd)
```
