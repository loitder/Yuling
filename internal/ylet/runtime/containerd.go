package runtime

import (
	"context"
	"fmt"
	"os"
	"strings"

	containerd "github.com/containerd/containerd/v2/client"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
)

var _ ContainerdProber = (*ContainerdClientProber)(nil)

// ContainerdClientProber probes containerd over its Unix socket using the official
// containerd v2 Go client SDK.
type ContainerdClientProber struct {
	socketPath string
}

// NewContainerdClientProber creates a ContainerdClientProber targeting socketPath.
func NewContainerdClientProber(socketPath string) *ContainerdClientProber {
	trimmed := strings.TrimSpace(socketPath)
	if trimmed == "" {
		trimmed = DefaultContainerdSocket
	}
	trimmed = strings.TrimPrefix(trimmed, "unix://")
	return &ContainerdClientProber{socketPath: trimmed}
}

// CheckContainerd connects to containerd and queries its Version RPC.
func (p *ContainerdClientProber) CheckContainerd(ctx context.Context) *nodev1.CheckItem {
	info, err := os.Stat(p.socketPath)
	if err != nil {
		return &nodev1.CheckItem{
			Name:   "containerd",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: fmt.Sprintf("containerd socket %s unavailable: %v", p.socketPath, err),
		}
	}
	if info.Mode()&os.ModeSocket == 0 {
		return &nodev1.CheckItem{
			Name:   "containerd",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: fmt.Sprintf("%s is not a Unix domain socket", p.socketPath),
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, DefaultProbeTimeout)
	defer cancel()

	client, err := containerd.New(p.socketPath, containerd.WithTimeout(DefaultProbeTimeout))
	if err != nil {
		return &nodev1.CheckItem{
			Name:   "containerd",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: fmt.Sprintf("connect containerd at %s: %v", p.socketPath, err),
		}
	}
	defer func() { _ = client.Close() }()

	ver, err := client.Version(probeCtx)
	if err != nil {
		return &nodev1.CheckItem{
			Name:   "containerd",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: fmt.Sprintf("query containerd version at %s: %v", p.socketPath, err),
		}
	}

	detail := fmt.Sprintf("containerd %s reachable at %s", ver.Version, p.socketPath)
	if rev := strings.TrimSpace(ver.Revision); rev != "" {
		detail = fmt.Sprintf("containerd %s (rev=%s) reachable at %s", ver.Version, rev, p.socketPath)
	}
	return &nodev1.CheckItem{
		Name:   "containerd",
		Status: nodev1.CheckStatus_CHECK_STATUS_PASS,
		Detail: detail,
	}
}
