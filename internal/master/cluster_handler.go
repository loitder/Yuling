package master

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	masterv1 "github.com/loitder/yuling/api/gen/go/yuling/master/v1"
)

// ClusterGRPCHandler implements yuling.master.v1.ClusterServiceServer for ylet compute nodes.
type ClusterGRPCHandler struct {
	masterv1.UnimplementedClusterServiceServer
	svc *Service
}

// NewClusterGRPCHandler constructs a ClusterGRPCHandler backed by svc.
func NewClusterGRPCHandler(svc *Service) (*ClusterGRPCHandler, error) {
	if svc == nil {
		return nil, errors.New("master: Service must not be nil")
	}
	return &ClusterGRPCHandler{svc: svc}, nil
}

// RegisterNode handles compute node join/refresh requests from ylet.
func (h *ClusterGRPCHandler) RegisterNode(
	ctx context.Context,
	req *masterv1.RegisterNodeRequest,
) (*masterv1.RegisterNodeResponse, error) {
	n := req.GetNode()
	if n == nil {
		return nil, status.Error(codes.InvalidArgument, "node payload must not be nil")
	}
	if strings.TrimSpace(n.GetNodeId()) == "" {
		return nil, status.Error(codes.InvalidArgument, "node.node_id must not be empty")
	}
	if strings.TrimSpace(n.GetAdvertiseEndpoint()) == "" {
		return nil, status.Error(codes.InvalidArgument, "node.advertise_endpoint must not be empty")
	}

	err := h.svc.RegisterNode(ctx, NodeRecord{
		NodeID:            n.GetNodeId(),
		AdvertiseEndpoint: n.GetAdvertiseEndpoint(),
		NodeVersion:       n.GetNodeVersion(),
		OS:                n.GetOs(),
		Arch:              n.GetArch(),
		DataDir:           n.GetDataDir(),
		Labels:            n.GetLabels(),
		MaxSandboxes:      n.GetMaxSandboxes(),
		ActiveSandboxes:   req.GetActiveSandboxes(),
		Healthy:           req.GetHealthy(),
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "register node: %v", err)
	}

	slog.Info(
		"cluster node registered",
		"node_id", n.GetNodeId(),
		"endpoint", n.GetAdvertiseEndpoint(),
		"os", n.GetOs(),
		"arch", n.GetArch(),
		"healthy", req.GetHealthy(),
	)

	return &masterv1.RegisterNodeResponse{
		HeartbeatIntervalSeconds: durationSeconds(h.svc.HeartbeatInterval()),
		LeaseTtlSeconds:          durationSeconds(h.svc.NodeLeaseTTL()),
	}, nil
}

// Heartbeat handles periodic lease renewals from ylet.
func (h *ClusterGRPCHandler) Heartbeat(
	ctx context.Context,
	req *masterv1.HeartbeatRequest,
) (*masterv1.HeartbeatResponse, error) {
	if strings.TrimSpace(req.GetNodeId()) == "" {
		return nil, status.Error(codes.InvalidArgument, "node_id must not be empty")
	}

	reregister, err := h.svc.HeartbeatNode(ctx, HeartbeatUpdate{
		NodeID:            req.GetNodeId(),
		Healthy:           req.GetHealthy(),
		ActiveSandboxes:   req.GetActiveSandboxes(),
		AdvertiseEndpoint: req.GetAdvertiseEndpoint(),
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "heartbeat node: %v", err)
	}

	return &masterv1.HeartbeatResponse{
		NextHeartbeatSeconds: durationSeconds(h.svc.HeartbeatInterval()),
		ReregisterRequired:   reregister,
	}, nil
}

// DeregisterNode handles graceful node departure notifications from ylet.
func (h *ClusterGRPCHandler) DeregisterNode(
	ctx context.Context,
	req *masterv1.DeregisterNodeRequest,
) (*masterv1.DeregisterNodeResponse, error) {
	if strings.TrimSpace(req.GetNodeId()) == "" {
		return nil, status.Error(codes.InvalidArgument, "node_id must not be empty")
	}

	if err := h.svc.DeregisterNode(ctx, req.GetNodeId()); err != nil {
		return nil, status.Errorf(codes.Internal, "deregister node: %v", err)
	}

	slog.Info("cluster node deregistered", "node_id", req.GetNodeId(), "reason", req.GetReason())
	return &masterv1.DeregisterNodeResponse{}, nil
}

func durationSeconds(d time.Duration) uint32 {
	secs := int64(d / time.Second)
	if secs < 1 {
		return 1
	}
	return uint32(secs)
}
