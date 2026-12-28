package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/loitder/yuling/pkg/options"
)

var _ Server = (*GRPCServer)(nil)

// GRPCServer wraps a google.golang.org/grpc.Server and its bound net.Listener,
// modeled after github.com/onexstack/onexstack/pkg/server.
type GRPCServer struct {
	srv          *grpc.Server
	lis          net.Listener
	healthServer *health.Server
}

// NewGRPCServer binds the configured listener, constructs a grpc.Server,
// invokes register to attach business services, and registers grpc_health_v1.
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

	lis, err := net.Listen(opts.Network, opts.Addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s %s: %w", opts.Network, opts.Addr, err)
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
		srv:          grpcsrv,
		lis:          lis,
		healthServer: healthServer,
	}, nil
}

// Addr returns the bound listener address.
func (s *GRPCServer) Addr() net.Addr {
	return s.lis.Addr()
}

// RunOrDie starts serving gRPC requests on the bound listener, exiting the
// process on any unrecoverable error.
func (s *GRPCServer) RunOrDie() {
	slog.Info("starting gRPC server", "addr", s.lis.Addr().String())
	if err := s.srv.Serve(s.lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		slog.Error("gRPC server exited with error", "addr", s.lis.Addr().String(), "err", err)
		os.Exit(1)
	}
}

// GracefulStop marks health status NOT_SERVING and drains active RPCs, falling
// back to a hard Stop if ctx expires before draining completes.
func (s *GRPCServer) GracefulStop(ctx context.Context) {
	slog.Info("gracefully stopping gRPC server", "addr", s.lis.Addr().String())
	s.healthServer.Shutdown()

	done := make(chan struct{})
	go func() {
		s.srv.GracefulStop()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
		slog.Warn("gRPC graceful stop timed out, forcing stop", "addr", s.lis.Addr().String(), "err", ctx.Err())
		s.srv.Stop()
		<-done
	}
}
