// Package runtime defines the node-local runtime interfaces (containerd and
// Rust yl-shim probers/drivers) consumed by ylet's biz layer.
package runtime

import (
	"context"
	"fmt"
	goruntime "runtime"
	"time"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	shimv1 "github.com/loitder/yuling/api/gen/go/yuling/shim/v1"
	"github.com/loitder/yuling/internal/shimclient"
)

const (
	// DefaultDataDir is the root XFS (reflink=1) directory for templates and sandboxes.
	DefaultDataDir = "/var/lib/yuling"

	// DefaultContainerdSocket is the default Unix domain socket path for containerd.
	DefaultContainerdSocket = "/run/containerd/containerd.sock"

	// DefaultShimBinary is the containerd-shim-v2 executable for io.containerd.yuling.v2.
	DefaultShimBinary = "containerd-shim-yuling-v2"

	// DefaultProbeTimeout bounds individual host and containerd probe invocations.
	DefaultProbeTimeout = 10 * time.Second
)

// HostProber executes deep Linux kernel/KVM/XFS/UFFD/TUN checks via Rust yl-shim.
type HostProber interface {
	ProbeHost(ctx context.Context, dataDir string) (*shimv1.HostProbeReport, error)
}

// ContainerdProber verifies local containerd daemon connectivity and version.
type ContainerdProber interface {
	CheckContainerd(ctx context.Context) *nodev1.CheckItem
}

// ShimProber verifies Rust containerd-shim-yuling-v2 readiness.
type ShimProber interface {
	CheckShim(ctx context.Context) *nodev1.CheckItem
}

// NewShimProbers prefers the live yl-shim ttrpc socket and falls back to
// executing the shim binary directly.
func NewShimProbers(extSocket, binary string) (HostProber, ShimProber, error) {
	if extSocket == "" {
		p := NewExecShimProber(binary)
		return p, p, nil
	}
	sc, err := shimclient.New(extSocket)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid runtime.shim-ext-socket: %w", err)
	}
	p, err := NewTTRPCProber(sc)
	if err != nil {
		return nil, nil, err
	}
	return p, p, nil
}

// MapProbeStatus translates a shim ProbeStatus into a Node API v1 CheckStatus.
func MapProbeStatus(status shimv1.ProbeStatus) nodev1.CheckStatus {
	switch status {
	case shimv1.ProbeStatus_PROBE_STATUS_PASS:
		return nodev1.CheckStatus_CHECK_STATUS_PASS
	case shimv1.ProbeStatus_PROBE_STATUS_WARN:
		return nodev1.CheckStatus_CHECK_STATUS_WARN
	case shimv1.ProbeStatus_PROBE_STATUS_FAIL:
		return nodev1.CheckStatus_CHECK_STATUS_FAIL
	default:
		return nodev1.CheckStatus_CHECK_STATUS_UNSPECIFIED
	}
}

// HostOSArch returns the local OS and canonical architecture name (e.g. aarch64, x86_64).
func HostOSArch() (string, string) {
	return goruntime.GOOS, canonicalArch(goruntime.GOARCH)
}

func canonicalArch(goArch string) string {
	switch goArch {
	case "arm64":
		return "aarch64"
	case "amd64":
		return "x86_64"
	default:
		return goArch
	}
}
