// Package ylet implements the Go compute node orchestrator daemon (aligned with
// Cubelet), bridging Node API v1 (gRPC) from yl-master to containerd and the
// Rust yl-shim (containerd-shim-yuling-v2) runtime over ttrpc.
package ylet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	containerd "github.com/containerd/containerd/v2/client"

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

	// DefaultRuntimeName is the containerd RuntimeClass / runtime v2 identifier.
	DefaultRuntimeName = "io.containerd.yuling.v2"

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

// TTRPCProber talks to a running Rust yl-shim instance over ttrpc on Unix domain sockets.
type TTRPCProber struct {
	client *shimclient.Client
}

// NewTTRPCProber wraps a shimclient.Client as both HostProber and ShimProber.
func NewTTRPCProber(client *shimclient.Client) (*TTRPCProber, error) {
	if client == nil {
		return nil, errors.New("ylet: shimclient must not be nil")
	}
	return &TTRPCProber{client: client}, nil
}

// ProbeHost invokes yuling.shim.v1.ShimExtService/RunHostProbe over ttrpc.
func (p *TTRPCProber) ProbeHost(ctx context.Context, dataDir string) (*shimv1.HostProbeReport, error) {
	return p.client.HostProbe(ctx, dataDir)
}

// CheckShim invokes yuling.shim.v1.ShimExtService/GetShimInfo over ttrpc.
func (p *TTRPCProber) CheckShim(ctx context.Context) *nodev1.CheckItem {
	info, err := p.client.ShimInfo(ctx)
	if err != nil {
		return &nodev1.CheckItem{
			Name:   "yl_shim",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: fmt.Sprintf("ttrpc ShimExtService unreachable at %s: %v", p.client.Endpoint(), err),
		}
	}
	return &nodev1.CheckItem{
		Name:   "yl_shim",
		Status: nodev1.CheckStatus_CHECK_STATUS_PASS,
		Detail: fmt.Sprintf(
			"%s v%s ready via ttrpc (%s)",
			info.GetRuntimeId(),
			info.GetShimVersion(),
			p.client.Endpoint(),
		),
	}
}

// ExecShimProber invokes the containerd-shim-yuling-v2 binary directly when no
// standalone ttrpc extension socket is configured.
type ExecShimProber struct {
	binary string
}

// NewExecShimProber constructs an ExecShimProber for binary (defaults to DefaultShimBinary).
func NewExecShimProber(binary string) *ExecShimProber {
	trimmed := strings.TrimSpace(binary)
	if trimmed == "" {
		trimmed = DefaultShimBinary
	}
	return &ExecShimProber{binary: trimmed}
}

type shimDoctorJSON struct {
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	DataDir string `json:"data_dir"`
	Checks  []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Detail string `json:"detail"`
	} `json:"checks"`
}

// ProbeHost runs "<shim-binary> doctor --data-dir <dir> --json" and decodes the report.
func (p *ExecShimProber) ProbeHost(ctx context.Context, dataDir string) (*shimv1.HostProbeReport, error) {
	probeCtx, cancel := context.WithTimeout(ctx, DefaultProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, p.binary, "doctor", "--data-dir", dataDir, "--json")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		// Exit code 2 means one or more host checks reported FAIL while emitting valid JSON.
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 || stdout.Len() == 0 {
			msg := strings.TrimSpace(stderr.String())
			if msg != "" {
				return nil, fmt.Errorf("run %s doctor: %w (%s)", p.binary, err, msg)
			}
			return nil, fmt.Errorf("run %s doctor: %w", p.binary, err)
		}
	}

	var raw shimDoctorJSON
	if decodeErr := json.Unmarshal(stdout.Bytes(), &raw); decodeErr != nil {
		return nil, fmt.Errorf("decode %s doctor JSON: %w", p.binary, decodeErr)
	}

	checks := make([]*shimv1.ProbeCheck, 0, len(raw.Checks))
	for _, c := range raw.Checks {
		checks = append(checks, &shimv1.ProbeCheck{
			Name:   c.Name,
			Status: parseProbeStatus(c.Status),
			Detail: c.Detail,
		})
	}
	return &shimv1.HostProbeReport{
		Os:      raw.OS,
		Arch:    raw.Arch,
		DataDir: raw.DataDir,
		Checks:  checks,
	}, nil
}

// CheckShim verifies that the containerd-shim-yuling-v2 executable is installed and runnable.
func (p *ExecShimProber) CheckShim(ctx context.Context) *nodev1.CheckItem {
	resolved, err := exec.LookPath(p.binary)
	if err != nil {
		return &nodev1.CheckItem{
			Name:   "yl_shim",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: fmt.Sprintf("shim binary %q not found in PATH: %v", p.binary, err),
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, DefaultProbeTimeout)
	defer cancel()
	out, err := exec.CommandContext(probeCtx, resolved, "--version").CombinedOutput()
	if err != nil {
		return &nodev1.CheckItem{
			Name:   "yl_shim",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: fmt.Sprintf("shim binary %s failed --version: %v", resolved, err),
		}
	}

	return &nodev1.CheckItem{
		Name:   "yl_shim",
		Status: nodev1.CheckStatus_CHECK_STATUS_PASS,
		Detail: fmt.Sprintf("%s (%s)", strings.TrimSpace(string(out)), resolved),
	}
}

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

func parseProbeStatus(s string) shimv1.ProbeStatus {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "pass":
		return shimv1.ProbeStatus_PROBE_STATUS_PASS
	case "warn":
		return shimv1.ProbeStatus_PROBE_STATUS_WARN
	case "fail":
		return shimv1.ProbeStatus_PROBE_STATUS_FAIL
	default:
		return shimv1.ProbeStatus_PROBE_STATUS_UNSPECIFIED
	}
}

func mapProbeStatus(status shimv1.ProbeStatus) nodev1.CheckStatus {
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

func fallbackHostOSArch() (string, string) {
	return runtime.GOOS, canonicalArch(runtime.GOARCH)
}
