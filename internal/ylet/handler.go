package ylet

import (
	"context"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
	"github.com/loitder/yuling/internal/nodeclient"
	"github.com/loitder/yuling/pkg/version"
)

var _ nodev1.NodeServiceServer = (*nodeHandler)(nil)

// nodeHandler implements yuling.node.v1.NodeService.
type nodeHandler struct {
	nodev1.UnimplementedNodeServiceServer
	doctor *doctor
}

// GetNodeInfo implements yuling.node.v1.NodeService/GetNodeInfo.
func (h *nodeHandler) GetNodeInfo(ctx context.Context, _ *nodev1.GetNodeInfoRequest) (*nodev1.GetNodeInfoResponse, error) {
	report := h.doctor.Report(ctx)
	return &nodev1.GetNodeInfoResponse{
		Info: &nodev1.NodeInfo{
			NodeVersion:     version.Short(),
			Os:              report.GetOs(),
			Arch:            report.GetArch(),
			DataDir:         h.doctor.dataDir,
			Healthy:         nodeclient.IsDoctorHealthy(report),
			ActiveSandboxes: 0,
		},
	}, nil
}

// RunDoctor implements yuling.node.v1.NodeService/RunDoctor.
func (h *nodeHandler) RunDoctor(ctx context.Context, _ *nodev1.RunDoctorRequest) (*nodev1.RunDoctorResponse, error) {
	return &nodev1.RunDoctorResponse{Report: h.doctor.Report(ctx)}, nil
}
