package server

import (
	"context"
	"errors"
	"log/slog"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/loitder/yuling/pkg/options"
)

var (
	_ Server    = (*GRPCServer)(nil)
	_ preBinder = (*GRPCServer)(nil)
)

// GRPCServer wraps a google.golang.org/grpc.Server configured via options.GRPCOptions.
type GRPCServer struct {
	listener
	srv          *grpc.Server
	healthServer *health.Server
}

// NewGRPCServer constructs a GRPCServer, invokes register to attach business
// gRPC services, and registers grpc_health_v1.
func NewGRPCServer(
	opts *options.GRPCOptions,
	serverOpts []grpc.ServerOption,
	register func(grpc.ServiceRegistrar),
) (*GRPCServer, error) {
	if opts == nil {
		return nil, errors.New("server: gRPC options must not be nil")
	}
	if register == nil {
		return nil, errors.New("server: gRPC service registrar callback must not be nil")
	}

	if opts.Timeout > 0 {
		serverOpts = append([]grpc.ServerOption{grpc.ConnectionTimeout(opts.Timeout)}, serverOpts...)
	}
	grpcsrv := grpc.NewServer(serverOpts...)
	register(grpcsrv)

	healthServer := health.NewServer()
	healthServer.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(grpcsrv, healthServer)

	return &GRPCServer{
		listener:     listener{network: opts.Network, addr: opts.Addr},
		srv:          grpcsrv,
		healthServer: healthServer,
	}, nil
}

// Run binds the listener if not already bound and serves gRPC requests until
// GracefulStop is called or an unrecoverable error occurs.
func (s *GRPCServer) Run() error {
	ln, err := s.take()
	if err != nil || ln == nil {
		return err
	}
	defer func() { _ = ln.Close() }()

	slog.Info("starting gRPC server", "addr", ln.display)
	if err := s.srv.Serve(ln); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}

// GracefulStop marks health status NOT_SERVING and drains active RPCs, falling
// back to a hard Stop if ctx expires before draining completes.
func (s *GRPCServer) GracefulStop(ctx context.Context) error {
	s.healthServer.Shutdown()
	if !s.stop() {
		s.srv.Stop()
		return nil
	}

	done := make(chan struct{})
	go func() {
		s.srv.GracefulStop()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		slog.Warn("gRPC graceful stop timed out, forcing stop", "err", ctx.Err())
		s.srv.Stop()
		<-done
		return ctx.Err()
	}
}
