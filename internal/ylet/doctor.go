package ylet

import (
	"context"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
)

// doctor aggregates host, containerd, and yl-shim readiness checks into a
// single Node API v1 DoctorReport.
type doctor struct {
	dataDir    string
	host       HostProber
	containerd ContainerdProber
	shim       ShimProber
}

// Report executes all readiness checks.
func (d *doctor) Report(ctx context.Context) *nodev1.DoctorReport {
	hostOS, hostArch := fallbackHostOSArch()
	report := &nodev1.DoctorReport{
		Os:      hostOS,
		Arch:    hostArch,
		DataDir: d.dataDir,
	}

	hostReport, err := d.host.ProbeHost(ctx, d.dataDir)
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
				Status: mapProbeStatus(c.GetStatus()),
				Detail: c.GetDetail(),
			})
		}
	}

	report.Checks = append(report.Checks, d.containerd.CheckContainerd(ctx))
	report.Checks = append(report.Checks, d.shim.CheckShim(ctx))
	return report
}

func checkStatusBadge(status nodev1.CheckStatus) string {
	switch status {
	case nodev1.CheckStatus_CHECK_STATUS_PASS:
		return "PASS"
	case nodev1.CheckStatus_CHECK_STATUS_WARN:
		return "WARN"
	case nodev1.CheckStatus_CHECK_STATUS_FAIL:
		return "FAIL"
	default:
		return "UNKN"
	}
}
