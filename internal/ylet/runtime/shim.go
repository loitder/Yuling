package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	shimv1 "github.com/loitder/yuling/api/gen/go/yuling/shim/v1"
	"github.com/loitder/yuling/internal/shimclient"
)

var (
	_ HostProber = (*TTRPCProber)(nil)
	_ ShimProber = (*TTRPCProber)(nil)
	_ HostProber = (*ExecShimProber)(nil)
	_ ShimProber = (*ExecShimProber)(nil)
)

// TTRPCProber talks to a running Rust yl-shim instance over ttrpc on Unix domain sockets.
type TTRPCProber struct {
	client *shimclient.Client
}

// NewTTRPCProber wraps a shimclient.Client as both HostProber and ShimProber.
func NewTTRPCProber(client *shimclient.Client) (*TTRPCProber, error) {
	if client == nil {
		return nil, errors.New("runtime: shimclient must not be nil")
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

type shimCapabilitiesJSON struct {
	RuntimeID   string   `json:"runtime_id"`
	ShimVersion string   `json:"shim_version"`
	ExtProtocol string   `json:"ext_protocol"`
	Features    []string `json:"features"`
}

// CheckShim verifies that the containerd-shim-yuling-v2 executable is installed
// and emits a valid compile-time capability manifest via --print-capabilities.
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

	cmd := exec.CommandContext(probeCtx, resolved, "--print-capabilities")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			err = fmt.Errorf("%w (%s)", err, msg)
		}
		return &nodev1.CheckItem{
			Name:   "yl_shim",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: fmt.Sprintf("shim binary %s failed --print-capabilities: %v", resolved, err),
		}
	}

	var caps shimCapabilitiesJSON
	if err := json.Unmarshal(stdout.Bytes(), &caps); err != nil || strings.TrimSpace(caps.RuntimeID) == "" {
		return &nodev1.CheckItem{
			Name:   "yl_shim",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: fmt.Sprintf("shim binary %s returned invalid --print-capabilities JSON", resolved),
		}
	}

	return &nodev1.CheckItem{
		Name:   "yl_shim",
		Status: nodev1.CheckStatus_CHECK_STATUS_PASS,
		Detail: fmt.Sprintf(
			"%s v%s (features=%s) (%s)",
			caps.RuntimeID,
			caps.ShimVersion,
			strings.Join(caps.Features, ","),
			resolved,
		),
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
