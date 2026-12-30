SHELL := /bin/bash
.DEFAULT_GOAL := help

TARGET_AARCH64 := aarch64-unknown-linux-musl
TARGET_X86_64  := x86_64-unknown-linux-musl
CARGO_TARGET_DIR ?= target
DIST_DIR         ?= dist
TOOLS_BIN        := $(CURDIR)/.tools/bin
export CARGO_TARGET_DIR

BUF_VERSION                 := v1.68.4
PROTOC_GEN_GO_VERSION       := v1.36.12
PROTOC_GEN_GO_GRPC_VERSION  := v1.6.2
PROTOC_GEN_GO_TTRPC_VERSION := v1.2.10

BUF                 := $(TOOLS_BIN)/buf
PROTOC_GEN_GO       := $(TOOLS_BIN)/protoc-gen-go
PROTOC_GEN_GO_GRPC  := $(TOOLS_BIN)/protoc-gen-go-grpc
PROTOC_GEN_GO_TTRPC := $(TOOLS_BIN)/protoc-gen-go-ttrpc

LIMA_INSTANCE ?= yuling-dev
LIMA_CONFIG   ?= hack/lima/yuling-dev.yaml
LIMA_BIN_DIR  ?= /usr/local/bin
DATA_DIR      ?= /var/lib/yuling

ZIGBUILD := uv tool run --from cargo-zigbuild==0.23.4 --with ziglang==0.15.2 cargo-zigbuild zigbuild
GO_LDFLAGS := -s -w

.PHONY: help setup-hooks tools-proto proto proto-check check check-go check-rust build build-aarch64 build-x86_64 build-all lima-up lima-install lima-assets lima-doctor lima-smoke lima-smoke-m1 lima-down

help:
	@echo "Yuling Go + Rust development targets:"
	@echo "  make setup-hooks   Configure Git core.hooksPath to .githooks"
	@echo "  make proto         Lint api/proto and regenerate Go Protobuf/gRPC stubs via buf"
	@echo "  make proto-check   Verify api/proto lint rules and generated Go code freshness"
	@echo "  make check         Run proto-check + Go (gofmt/vet/test -race) + Rust (fmt/clippy 3-target/test)"
	@echo "  make build         Cross-compile Go + Rust static binaries for Linux ARM64 (dist/linux-arm64)"
	@echo "  make build-x86_64  Cross-compile Go + Rust static binaries for Linux amd64 (dist/linux-amd64)"
	@echo "  make build-all     Cross-compile both Linux ARM64 and amd64 release bundles"
	@echo "  make lima-up       Create/start the yuling-dev Lima VM (nested KVM + XFS reflink)"
	@echo "  make lima-install  Build and install all 5 binaries into $(LIMA_INSTANCE)"
	@echo "  make lima-assets   Download Firecracker/kernel and build minimal ext4 rootfs in $(LIMA_INSTANCE)"
	@echo "  make lima-doctor   Run Rust containerd-shim-yuling-v2 doctor inside $(LIMA_INSTANCE)"
	@echo "  make lima-smoke    Run full Go -> containerd / Rust yl-shim integration smoke test inside $(LIMA_INSTANCE)"
	@echo "  make lima-smoke-m1 Run M1.1 real Firecracker MicroVM boot + yld vsock Ping smoke inside $(LIMA_INSTANCE)"
	@echo "  make lima-down     Stop $(LIMA_INSTANCE)"

setup-hooks:
	git config core.hooksPath .githooks
	@echo "Configured git core.hooksPath=.githooks"

$(BUF):
	@mkdir -p $(TOOLS_BIN)
	GOBIN=$(TOOLS_BIN) go install github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)

$(PROTOC_GEN_GO):
	@mkdir -p $(TOOLS_BIN)
	GOBIN=$(TOOLS_BIN) go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)

$(PROTOC_GEN_GO_GRPC):
	@mkdir -p $(TOOLS_BIN)
	GOBIN=$(TOOLS_BIN) go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION)

$(PROTOC_GEN_GO_TTRPC):
	@mkdir -p $(TOOLS_BIN)
	GOBIN=$(TOOLS_BIN) go install github.com/containerd/ttrpc/cmd/protoc-gen-go-ttrpc@$(PROTOC_GEN_GO_TTRPC_VERSION)

tools-proto: $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC) $(PROTOC_GEN_GO_TTRPC)

proto: tools-proto
	cd api && PATH="$(TOOLS_BIN):$$PATH" $(BUF) lint
	cd api && PATH="$(TOOLS_BIN):$$PATH" $(BUF) generate --clean

proto-check: tools-proto
	cd api && PATH="$(TOOLS_BIN):$$PATH" $(BUF) lint
	@tmp_out=$$(mktemp -d); trap 'rm -rf "$$tmp_out"' EXIT; \
		(cd api && PATH="$(TOOLS_BIN):$$PATH" $(BUF) generate -o "$$tmp_out") && \
		diff -ru api/gen/go "$$tmp_out/gen/go" || { \
			echo "Generated Go protobuf files in api/gen/go are out of date; run 'make proto'" >&2; \
			exit 1; \
		}

check: proto-check check-go check-rust

check-go:
	@unformatted="$$(gofmt -l cmd internal pkg)"; \
	if [ -n "$$unformatted" ]; then \
		echo "Unformatted Go files:" >&2; echo "$$unformatted" >&2; exit 1; \
	fi
	go vet ./...
	go test -race ./...

check-rust:
	cargo fmt --all -- --check
	cargo clippy --workspace --all-targets --all-features -- -D warnings
	cargo clippy --workspace --target $(TARGET_AARCH64) --all-targets --all-features -- -D warnings
	cargo clippy --workspace --target $(TARGET_X86_64) --all-targets --all-features -- -D warnings
	cargo test --workspace

build: build-aarch64

build-aarch64:
	@command -v uv >/dev/null || { echo "Missing uv: install from https://docs.astral.sh/uv/" >&2; exit 1; }
	$(ZIGBUILD) --release --target $(TARGET_AARCH64) --workspace --bins
	mkdir -p $(DIST_DIR)/linux-arm64
	cp $(CARGO_TARGET_DIR)/$(TARGET_AARCH64)/release/containerd-shim-yuling-v2 $(DIST_DIR)/linux-arm64/containerd-shim-yuling-v2
	cp $(CARGO_TARGET_DIR)/$(TARGET_AARCH64)/release/yld $(DIST_DIR)/linux-arm64/yld
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="$(GO_LDFLAGS)" -o $(DIST_DIR)/linux-arm64/yl-master ./cmd/yl-master
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="$(GO_LDFLAGS)" -o $(DIST_DIR)/linux-arm64/ylet ./cmd/ylet
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="$(GO_LDFLAGS)" -o $(DIST_DIR)/linux-arm64/ylctl ./cmd/ylctl

build-x86_64:
	@command -v uv >/dev/null || { echo "Missing uv: install from https://docs.astral.sh/uv/" >&2; exit 1; }
	$(ZIGBUILD) --release --target $(TARGET_X86_64) --workspace --bins
	mkdir -p $(DIST_DIR)/linux-amd64
	cp $(CARGO_TARGET_DIR)/$(TARGET_X86_64)/release/containerd-shim-yuling-v2 $(DIST_DIR)/linux-amd64/containerd-shim-yuling-v2
	cp $(CARGO_TARGET_DIR)/$(TARGET_X86_64)/release/yld $(DIST_DIR)/linux-amd64/yld
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="$(GO_LDFLAGS)" -o $(DIST_DIR)/linux-amd64/yl-master ./cmd/yl-master
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="$(GO_LDFLAGS)" -o $(DIST_DIR)/linux-amd64/ylet ./cmd/ylet
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="$(GO_LDFLAGS)" -o $(DIST_DIR)/linux-amd64/ylctl ./cmd/ylctl

build-all: build-aarch64 build-x86_64

lima-up:
	limactl validate $(LIMA_CONFIG)
	@if limactl list -q | grep -qx "$(LIMA_INSTANCE)"; then \
		limactl start "$(LIMA_INSTANCE)"; \
	else \
		limactl start --name="$(LIMA_INSTANCE)" --tty=false $(LIMA_CONFIG); \
	fi

lima-install: build-aarch64
	bash hack/lima/install.sh "$(LIMA_INSTANCE)" "$(DIST_DIR)/linux-arm64" "$(LIMA_BIN_DIR)"

lima-assets: lima-install
	limactl copy hack/lima/setup-m1-assets.sh "$(LIMA_INSTANCE):/tmp/yuling-setup-m1-assets.sh"
	limactl shell --workdir=/tmp "$(LIMA_INSTANCE)" sudo -u sandbox \
		env YULING_BIN_DIR="$(LIMA_BIN_DIR)" YULING_DATA_DIR="$(DATA_DIR)" \
		bash /tmp/yuling-setup-m1-assets.sh

lima-doctor:
	limactl shell --workdir=/tmp "$(LIMA_INSTANCE)" sudo -u sandbox "$(LIMA_BIN_DIR)/containerd-shim-yuling-v2" doctor --data-dir "$(DATA_DIR)"

lima-smoke: lima-install
	limactl copy hack/lima/smoke-m0.sh "$(LIMA_INSTANCE):/tmp/yuling-smoke-m0.sh"
	limactl shell --workdir=/tmp "$(LIMA_INSTANCE)" sudo -u sandbox \
		env YULING_BIN_DIR="$(LIMA_BIN_DIR)" YULING_DATA_DIR="$(DATA_DIR)" \
		bash /tmp/yuling-smoke-m0.sh

lima-smoke-m1: lima-assets
	limactl copy hack/lima/smoke-m1-boot.sh "$(LIMA_INSTANCE):/tmp/yuling-smoke-m1-boot.sh"
	limactl shell --workdir=/tmp "$(LIMA_INSTANCE)" sudo -u sandbox \
		env YULING_BIN_DIR="$(LIMA_BIN_DIR)" YULING_DATA_DIR="$(DATA_DIR)" \
		bash /tmp/yuling-smoke-m1-boot.sh

lima-down:
	limactl stop "$(LIMA_INSTANCE)"
