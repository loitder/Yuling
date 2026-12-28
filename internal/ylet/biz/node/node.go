// Package node implements compute node info and readiness doctor aggregation
// for ylet over runtime prober interfaces.
package node

import (
	"context"
	"errors"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/internal/ylet/runtime"
	"github.com/loitder/yuling/pkg/version"
)

// NodeBiz defines node-level health and identity business operations on ylet.
type NodeBiz interface {
	DataDir() string
	Info(ctx context.Context) *nodev1.NodeInfo
	Doctor(ctx context.Context) *nodev1.DoctorReport
}

// Biz aggregates host, containerd, and yl-shim readiness probes into Node API v1 views.
type Biz struct {
	dataDir    string
	host       runtime.HostProber
	containerd runtime.ContainerdProber
	shim       runtime.ShimProber
}

var _ NodeBiz = (*Biz)(nil)

// New constructs a node Biz backed by host, containerd, and shim probers.
func New(dataDir string, host runtime.HostProber, ctrd runtime.ContainerdProber, shim runtime.ShimProber) (*Biz, error) {
	if host == nil {
		return nil, errors.New("ylet node biz: host prober must not be nil")
	}
	if ctrd == nil {
		return nil, errors.New("ylet node biz: containerd prober must not be nil")
	}
	if shim == nil {
		return nil, errors.New("ylet node biz: shim prober must not be nil")
	}
	return &Biz{
		dataDir:    dataDir,
		host:       host,
		containerd: ctrd,
		shim:       shim,
	}, nil
}

// DataDir returns the configured root data directory on this node.
func (b *Biz) DataDir() string {
	return b.dataDir
}

// Info computes the live NodeInfo snapshot from a doctor readiness run.
func (b *Biz) Info(ctx context.Context) *nodev1.NodeInfo {
	report := b.Doctor(ctx)
	return &nodev1.NodeInfo{
		NodeVersion:     version.Short(),
		Os:              report.GetOs(),
		Arch:            report.GetArch(),
		DataDir:         b.dataDir,
		Healthy:         nodeclient.IsDoctorHealthy(report),
		ActiveSandboxes: 0,
	}
}

// Doctor executes host, containerd, and yl-shim readiness probes.
func (b *Biz) Doctor(ctx context.Context) *nodev1.DoctorReport {
	hostOS, hostArch := runtime.HostOSArch()
	report := &nodev1.DoctorReport{
		Os:      hostOS,
		Arch:    hostArch,
		DataDir: b.dataDir,
	}

	hostReport, err := b.host.ProbeHost(ctx, b.dataDir)
	if err != nil {
		report.Checks = append(report.Checks, &nodev1.CheckItem{
			Name:   "host_probe",
			Status: nodev1.CheckStatus_CHECK_STATUS_FAIL,
			Detail: err.Error(),
		})
	} else {
		if hostReport.GetOs() != "" {
			report.Os = hostReport.GetOs()
		}
		if hostReport.GetArch() != "" {
			report.Arch = hostReport.GetArch()
		}
		if hostReport.GetDataDir() != "" {
			report.DataDir = hostReport.GetDataDir()
		}
		for _, c := range hostReport.GetChecks() {
			report.Checks = append(report.Checks, &nodev1.CheckItem{
				Name:   c.GetName(),
				Status: runtime.MapProbeStatus(c.GetStatus()),
				Detail: c.GetDetail(),
			})
		}
	}

	report.Checks = append(report.Checks, b.containerd.CheckContainerd(ctx))
	report.Checks = append(report.Checks, b.shim.CheckShim(ctx))
	return report
}
