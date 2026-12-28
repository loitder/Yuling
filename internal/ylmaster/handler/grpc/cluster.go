package grpc

import (
	"context"
	"log/slog"
	"strings"
	"time"

	masterv1 "github.com/loitder/yuling/api/gen/go/yuling/master/v1"
	"github.com/loitder/yuling/internal/ylmaster/model"
	"github.com/loitder/yuling/pkg/errorsx"
)

// RegisterNode handles compute node join/refresh requests from ylet.
func (h *Handler) RegisterNode(
	ctx context.Context,
	req *masterv1.RegisterNodeRequest,
) (*masterv1.RegisterNodeResponse, error) {
	n := req.GetNode()
	if n == nil {
		return nil, errorsx.ErrInvalidArgument.WithMessage("node payload must not be nil")
	}
	if strings.TrimSpace(n.GetNodeId()) == "" {
		return nil, errorsx.ErrInvalidArgument.WithMessage("node.node_id must not be empty")
	}
	if strings.TrimSpace(n.GetAdvertiseEndpoint()) == "" {
		return nil, errorsx.ErrInvalidArgument.WithMessage("node.advertise_endpoint must not be empty")
	}

	nodes := h.biz.Nodes()
	if err := nodes.Register(ctx, model.NodeRecord{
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
	}); err != nil {
		return nil, err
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
		HeartbeatIntervalSeconds: durationSeconds(nodes.HeartbeatInterval()),
		LeaseTtlSeconds:          durationSeconds(nodes.NodeLeaseTTL()),
	}, nil
}

// Heartbeat handles periodic lease renewals from ylet.
func (h *Handler) Heartbeat(
	ctx context.Context,
	req *masterv1.HeartbeatRequest,
) (*masterv1.HeartbeatResponse, error) {
	if strings.TrimSpace(req.GetNodeId()) == "" {
		return nil, errorsx.ErrInvalidArgument.WithMessage("node_id must not be empty")
	}

	nodes := h.biz.Nodes()
	reregister, err := nodes.Heartbeat(ctx, model.HeartbeatUpdate{
		NodeID:            req.GetNodeId(),
		Healthy:           req.GetHealthy(),
		ActiveSandboxes:   req.GetActiveSandboxes(),
		AdvertiseEndpoint: req.GetAdvertiseEndpoint(),
	})
	if err != nil {
		return nil, err
	}

	return &masterv1.HeartbeatResponse{
		NextHeartbeatSeconds: durationSeconds(nodes.HeartbeatInterval()),
		ReregisterRequired:   reregister,
	}, nil
}

// DeregisterNode handles graceful node departure notifications from ylet.
func (h *Handler) DeregisterNode(
	ctx context.Context,
	req *masterv1.DeregisterNodeRequest,
) (*masterv1.DeregisterNodeResponse, error) {
	if strings.TrimSpace(req.GetNodeId()) == "" {
		return nil, errorsx.ErrInvalidArgument.WithMessage("node_id must not be empty")
	}

	if err := h.biz.Nodes().Deregister(ctx, req.GetNodeId()); err != nil {
		return nil, err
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
