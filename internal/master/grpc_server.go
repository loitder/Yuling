package master

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	masterv1 "github.com/loitder/yuling/api/gen/go/yuling/master/v1"
	"github.com/loitder/yuling/pkg/version"
)

// DefaultClusterGRPCAddr is the default internal gRPC endpoint where ylet nodes
// register and send lease heartbeats to yl-master.
const DefaultClusterGRPCAddr = "127.0.0.1:9080"

// DefaultShutdownTimeout bounds graceful gRPC draining during shutdown.
const DefaultShutdownTimeout = 5 * time.Second

// ClusterGRPCConfig configures the control plane internal ClusterService gRPC server.
type ClusterGRPCConfig struct {
	ListenEndpoint  string
	ShutdownTimeout time.Duration
	Service         *Service
}

// ClusterGRPCServer serves yuling.master.v1.ClusterService to ylet compute nodes.
type ClusterGRPCServer struct {
	masterv1.UnimplementedClusterServiceServer
	cfg ClusterGRPCConfig
}

// NewClusterGRPCServer constructs a ClusterGRPCServer backed by cfg.Service.
func NewClusterGRPCServer(cfg ClusterGRPCConfig) (*ClusterGRPCServer, error) {
	if cfg.Service == nil {
		return nil, errors.New("master: ClusterGRPCConfig.Service must not be nil")
	}
	if strings.TrimSpace(cfg.ListenEndpoint) == "" {
		cfg.ListenEndpoint = DefaultClusterGRPCAddr
	}
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = DefaultShutdownTimeout
	}
	return &ClusterGRPCServer{cfg: cfg}, nil
}

// RegisterNode handles compute node join/refresh requests from ylet.
func (s *ClusterGRPCServer) RegisterNode(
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

	err := s.cfg.Service.RegisterNode(ctx, NodeRecord{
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

	log.Printf(
		"cluster: node registered id=%s endpoint=%s os=%s arch=%s healthy=%v",
		n.GetNodeId(),
		n.GetAdvertiseEndpoint(),
		n.GetOs(),
		n.GetArch(),
		req.GetHealthy(),
	)

	return &masterv1.RegisterNodeResponse{
		HeartbeatIntervalSeconds: durationSeconds(s.cfg.Service.HeartbeatInterval()),
		LeaseTtlSeconds:          durationSeconds(s.cfg.Service.NodeLeaseTTL()),
	}, nil
}

// Heartbeat handles periodic lease renewals from ylet.
func (s *ClusterGRPCServer) Heartbeat(
	ctx context.Context,
	req *masterv1.HeartbeatRequest,
) (*masterv1.HeartbeatResponse, error) {
	if strings.TrimSpace(req.GetNodeId()) == "" {
		return nil, status.Error(codes.InvalidArgument, "node_id must not be empty")
	}

	reregister, err := s.cfg.Service.HeartbeatNode(ctx, HeartbeatUpdate{
		NodeID:            req.GetNodeId(),
		Healthy:           req.GetHealthy(),
		ActiveSandboxes:   req.GetActiveSandboxes(),
		AdvertiseEndpoint: req.GetAdvertiseEndpoint(),
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "heartbeat node: %v", err)
	}

	return &masterv1.HeartbeatResponse{
		NextHeartbeatSeconds: durationSeconds(s.cfg.Service.HeartbeatInterval()),
		ReregisterRequired:   reregister,
	}, nil
}

// DeregisterNode handles graceful node departure notifications from ylet.
func (s *ClusterGRPCServer) DeregisterNode(
	ctx context.Context,
	req *masterv1.DeregisterNodeRequest,
) (*masterv1.DeregisterNodeResponse, error) {
	if strings.TrimSpace(req.GetNodeId()) == "" {
		return nil, status.Error(codes.InvalidArgument, "node_id must not be empty")
	}

	if err := s.cfg.Service.DeregisterNode(ctx, req.GetNodeId()); err != nil {
		return nil, status.Errorf(codes.Internal, "deregister node: %v", err)
	}

	log.Printf("cluster: node deregistered id=%s reason=%q", req.GetNodeId(), req.GetReason())
	return &masterv1.DeregisterNodeResponse{}, nil
}

// Run binds the configured TCP or Unix endpoint, serves ClusterService, and
// shuts down gracefully when ctx is canceled.
func (s *ClusterGRPCServer) Run(ctx context.Context) error {
	ln, normalized, cleanup, err := listenClusterEndpoint(s.cfg.ListenEndpoint)
	if err != nil {
		return err
	}
	defer cleanup()

	grpcServer := grpc.NewServer()
	masterv1.RegisterClusterServiceServer(grpcServer, s)

	errCh := make(chan error, 1)
	go func() {
		log.Printf(
			"yl-master %s cluster gRPC listening on %s (protocol=grpc/yuling.master.v1.ClusterService)",
			version.Short(),
			normalized,
		)
		if serveErr := grpcServer.Serve(ln); serveErr != nil {
			errCh <- serveErr
		}
		close(errCh)
	}()

	select {
	case serveErr := <-errCh:
		return serveErr
	case <-ctx.Done():
		done := make(chan struct{})
		go func() {
			grpcServer.GracefulStop()
			close(done)
		}()

		timer := time.NewTimer(s.cfg.ShutdownTimeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			grpcServer.Stop()
		}
		return nil
	}
}

func durationSeconds(d time.Duration) uint32 {
	secs := int64(d / time.Second)
	if secs < 1 {
		return 1
	}
	return uint32(secs)
}

func listenClusterEndpoint(endpoint string) (net.Listener, string, func(), error) {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return nil, "", nil, errors.New("cluster gRPC listen endpoint must not be empty")
	}
	if strings.HasPrefix(trimmed, "/") {
		trimmed = "unix://" + trimmed
	}

	if strings.HasPrefix(trimmed, "unix://") {
		sockPath := strings.TrimPrefix(trimmed, "unix://")
		if sockPath == "" || !strings.HasPrefix(sockPath, "/") {
			return nil, "", nil, fmt.Errorf("cluster unix endpoint %q must be an absolute path", endpoint)
		}
		if err := os.MkdirAll(filepath.Dir(sockPath), 0o755); err != nil {
			return nil, "", nil, fmt.Errorf("create cluster socket dir: %w", err)
		}
		if info, err := os.Lstat(sockPath); err == nil {
			if info.Mode()&os.ModeSocket == 0 {
				return nil, "", nil, fmt.Errorf("refusing to remove non-socket file at %s", sockPath)
			}
			if err := os.Remove(sockPath); err != nil {
				return nil, "", nil, fmt.Errorf("remove stale cluster socket: %w", err)
			}
		}
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			return nil, "", nil, fmt.Errorf("bind cluster Unix socket %s: %w", sockPath, err)
		}
		if err := os.Chmod(sockPath, 0o660); err != nil {
			_ = ln.Close()
			_ = os.Remove(sockPath)
			return nil, "", nil, fmt.Errorf("chmod cluster Unix socket %s: %w", sockPath, err)
		}
		cleanup := func() {
			_ = ln.Close()
			_ = os.Remove(sockPath)
		}
		return ln, trimmed, cleanup, nil
	}

	hostPort := trimmed
	scheme := "grpc"
	if strings.Contains(trimmed, "://") {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return nil, "", nil, fmt.Errorf("parse cluster listen endpoint %q: %w", endpoint, err)
		}
		switch parsed.Scheme {
		case "grpc", "tcp":
			scheme = parsed.Scheme
			hostPort = parsed.Host
		default:
			return nil, "", nil, fmt.Errorf("unsupported cluster listen scheme %q", parsed.Scheme)
		}
	}
	if _, _, err := net.SplitHostPort(hostPort); err != nil {
		return nil, "", nil, fmt.Errorf("invalid cluster TCP listen endpoint %q: %w", endpoint, err)
	}
	ln, err := net.Listen("tcp", hostPort)
	if err != nil {
		return nil, "", nil, fmt.Errorf("bind cluster TCP listener %s: %w", hostPort, err)
	}
	return ln, scheme + "://" + hostPort, func() { _ = ln.Close() }, nil
}
