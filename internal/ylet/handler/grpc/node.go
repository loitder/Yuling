package grpc

import (
	"context"

	nodev1 "github.com/loitder/yuling/api/gen/go/yuling/node/v1"
)

// GetNodeInfo implements yuling.node.v1.NodeService/GetNodeInfo.
func (h *Handler) GetNodeInfo(ctx context.Context, _ *nodev1.GetNodeInfoRequest) (*nodev1.GetNodeInfoResponse, error) {
	return &nodev1.GetNodeInfoResponse{
		Info: h.biz.Node().Info(ctx),
	}, nil
}

// RunDoctor implements yuling.node.v1.NodeService/RunDoctor.
func (h *Handler) RunDoctor(ctx context.Context, _ *nodev1.RunDoctorRequest) (*nodev1.RunDoctorResponse, error) {
	return &nodev1.RunDoctorResponse{
		Report: h.biz.Node().Doctor(ctx),
	}, nil
}
